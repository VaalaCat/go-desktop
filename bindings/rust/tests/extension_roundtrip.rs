// Real Go WASI guest and real Session stdio fixture, with independent bounded
// binary file payloads. No desktop or host filesystem is opened by the peer.
use anyhow::{ensure, Context, Result};
use serde_json::{json, Value};
use std::{
    env, fs,
    io::{Read, Write},
    process::{ChildStdin, Command, Stdio},
    sync::mpsc::{self, Receiver},
    thread,
    time::{Duration, Instant},
};
use go_desktop_wasi::{
    NativeExtensionFeatures, NativeExtensionResult, NativeFeatures, NativeVisualMode, Options,
    Reactor, Status,
};

struct Transport {
    stdin: ChildStdin,
    rx: Receiver<Vec<u8>>,
    incoming: Vec<u8>,
}
impl Transport {
    fn pump(&mut self, guest: &mut Reactor) -> Result<()> {
        let mut out = [0u8; 37];
        let n = guest.drain(&mut out)?;
        if n != 0 {
            self.stdin.write_all(&out[..n])?;
            self.stdin.flush()?;
        }
        if self.incoming.is_empty() {
            if let Ok(v) = self.rx.try_recv() {
                self.incoming = v;
            }
        }
        if !self.incoming.is_empty() {
            let n = guest.feed(&self.incoming)?;
            self.incoming.drain(..n);
        }
        guest.step()?;
        ensure!(
            guest.queue()?.status != Status::Failed,
            "guest failure {}",
            guest.last_error()?
        );
        thread::sleep(Duration::from_millis(1));
        Ok(())
    }
    fn until_result(&mut self, guest: &mut Reactor) -> Result<NativeExtensionResult> {
        let deadline = Instant::now() + Duration::from_secs(15);
        loop {
            if let Some(result) = guest.next_native_extension()? {
                return Ok(result);
            }
            self.pump(guest)?;
            ensure!(Instant::now() < deadline, "extension result timeout");
        }
    }
    fn request(&mut self, guest: &mut Reactor, metadata: Value, data: &[u8]) -> Result<(Value, Vec<u8>)> {
        guest.begin_native_extension(&metadata.to_string(), data)?;
        let result = self.until_result(guest)?;
        Ok((serde_json::from_str(&result.metadata)?, result.data))
    }
    fn ok(&mut self, guest: &mut Reactor, metadata: Value, data: &[u8]) -> Result<(Value, Vec<u8>)> {
        let (result, bytes) = self.request(guest, metadata, data)?;
        ensure!(result["ok"] == true, "extension failed: {result}");
        Ok((result["value"].clone(), bytes))
    }
}

#[test]
fn real_direct_extensions() -> Result<()> {
    let wasm = env::var("GO_DESKTOP_WASI_PATH").context("set GO_DESKTOP_WASI_PATH")?;
    let peer = env::var("GO_DESKTOP_EXTENSION_PEER").context("set GO_DESKTOP_EXTENSION_PEER")?;
    // Use the public custom-engine entry point for low compile latency in
    // this integration test; real guest execution remains Wasmtime/Cranelift.
    let mut config=wasmtime::Config::new();
    config.cranelift_opt_level(wasmtime::OptLevel::None);
    let engine=wasmtime::Engine::new(&config)?;
    let module = Reactor::compile_with_engine(&engine, &fs::read(wasm)?)?;
    let expected = NativeExtensionFeatures {
        files: true,
        semantic: true,
        semantic_actions: true,
        virtual_outputs: true,
        virtual_output_management: true,
    };
    let mut guest = Reactor::open_native_extended(
        &module,
        Options {
            queue_capacity: 101,
            max_pixels: 100_000,
            allow_trusted_none: true,
            ..Options::default()
        },
        NativeFeatures::default(),
        NativeVisualMode::Exact,
        &[],
        expected,
    )?;
    let mut child = Command::new(peer)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()?;
    let stdin = child.stdin.take().context("fixture stdin")?;
    let mut stdout = child.stdout.take().context("fixture stdout")?;
    let (tx, rx) = mpsc::sync_channel::<Vec<u8>>(8);
    let reader = thread::spawn(move || {
        let mut b = [0u8; 37];
        while let Ok(n) = stdout.read(&mut b) {
            if n == 0 || tx.send(b[..n].to_vec()).is_err() {
                break;
            }
        }
    });
    let mut transport = Transport { stdin, rx, incoming: Vec::new() };
    let result = (|| -> Result<()> {
        let deadline = Instant::now() + Duration::from_secs(15);
        while guest.queue()?.status != Status::Ready {
            transport.pump(&mut guest)?;
            ensure!(Instant::now() < deadline, "guest not ready");
        }
        ensure!(guest.native_extension_features()? == expected, "extension mismatch");

        // Invalid metadata is rejected and can't consume a result slot.
        ensure!(guest.begin_native_extension("[]", &[]).is_err(), "invalid request accepted");
        guest.begin_native_extension(r#"{"operation":"file-offer"}"#, &[])?;
        ensure!(
            guest
                .begin_native_extension(r#"{"operation":"file-offer"}"#, &[])
                .is_err(),
            "pending request was replaced"
        );
        let result = transport.until_result(&mut guest)?;
        let info: Value = serde_json::from_str(&result.metadata)?;
        ensure!(info["ok"] == true && result.data.is_empty(), "offer response: {info}");
        let offer = &info["value"];
        let generation = offer["generation"].as_str().context("generation not string")?;
        ensure!(offer["files"][0]["Name"] == "下载.bin", "wrong file name");
        let remote = b"P25 remote clipboard\x00\xff";
        ensure!(offer["files"][0]["Size"] == remote.len(), "wrong offer size");
        let mut downloaded = Vec::new();
        for offset in (0..remote.len()).step_by(7) {
            let length = (remote.len() - offset).min(7);
            let (_, bytes) = transport.ok(
                &mut guest,
                json!({"operation":"file-read","generation":generation,"index":0,"offset":offset.to_string(),"length":length}),
                &[],
            )?;
            downloaded.extend(bytes);
        }
        ensure!(downloaded == remote, "download changed binary bytes");

        let upload = b"P25 client upload\x00\xfe";
        let (denied, data) = transport.request(
            &mut guest,
            json!({"operation":"file-begin","files":[{"Name":"wrong.bin","Size":upload.len()}]}),
            &[],
        )?;
        ensure!(denied["ok"] == false && data.is_empty(), "unauthorized sink accepted");
        let (offer, _) = transport.ok(
            &mut guest,
            json!({"operation":"file-begin","files":[{"Name":"upload.bin","Size":upload.len()}]}),
            &[],
        )?;
        let generation = offer["generation"].as_str().context("upload generation")?;
        for (seq, chunk) in upload.chunks(5).enumerate() {
            let (_, data) = transport.ok(
                &mut guest,
                json!({"operation":"file-write","generation":generation,"index":0,"offset":(seq*5).to_string()}),
                chunk,
            )?;
            ensure!(data.is_empty(), "write receipt has unexpected data");
        }
        transport.ok(&mut guest,json!({"operation":"file-finish","generation":generation}), &[])?;
        let (stale, _) = transport.request(
            &mut guest,
            json!({"operation":"file-write","generation":generation,"index":0,"offset":"0"}),
            &[42],
        )?;
        ensure!(stale["ok"] == false, "committed upload reused");

        let (tree, _) = transport.ok(&mut guest,json!({"operation":"semantic-snapshot"}), &[])?;
        let nodes=tree["Nodes"].as_array().context("semantic nodes")?;
        ensure!(nodes.len()==3, "invalid tree");
        ensure!(!tree.to_string().contains("private title")&&!tree.to_string().contains("never disclose")&&!tree.to_string().contains("local-button"),"native identities/names leaked");
        let button=nodes.iter().find(|node|node["Role"]=="button").context("no fixture button")?;
        let button_ref=button["Ref"].as_str().context("button ref")?;
        let protected=nodes.iter().find(|node|node["State"]["Protected"]==true).context("protected node missing")?;
        ensure!(protected["Name"]==""&&(protected["Actions"].is_null()||protected["Actions"].as_array().is_some_and(|a|a.is_empty())),"protected node disclosed actions/name");
        transport.ok(&mut guest,json!({"operation":"semantic-action","ref":button_ref,"action":{"Kind":"invoke","Name":"press"}}), &[])?;

        let (outputs,_) = transport.ok(&mut guest,json!({"operation":"virtual-outputs"}), &[])?;
        ensure!(outputs[0]["ID"]=="fixture-output"&&outputs[0]["Enabled"]==false,"initial virtual fixture state");
        transport.ok(&mut guest,json!({"operation":"virtual-output-set","virtualID":"fixture-output","enabled":true}),&[])?;
        let (outputs,_) = transport.ok(&mut guest,json!({"operation":"virtual-outputs"}), &[])?;
        ensure!(outputs[0]["Enabled"]==true&&outputs[0]["CaptureDisplayID"]=="fixture-display","virtual topology state");
        println!("PASS Rust P25 native extensions: real Go WASI Session, byte-exact bidirectional file transfer, protected semantic scope/action, virtual output fixture lifecycle");
        Ok(())
    })();
    drop(transport);
    let _ = child.kill();
    let _ = child.wait();
    let _ = reader.join();
    result
}
