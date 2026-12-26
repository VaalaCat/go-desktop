use anyhow::{Context, Result, ensure};
use std::{
    env, fs,
    io::{Read, Write},
    process::{Command, Stdio},
    sync::mpsc,
    thread,
    time::{Duration, Instant},
};
use go_desktop_wasi::{NativeFeatures, NativeVisualUpdate, Options, Reactor, Status};
#[test]
fn real_direct_hybrid_visual() -> Result<()> {
    let wasm = env::var("GO_DESKTOP_WASI_PATH").context("set GO_DESKTOP_WASI_PATH")?;
    let peer = env::var("GO_DESKTOP_HYBRID_PEER").context("set GO_DESKTOP_HYBRID_PEER")?;
    let fixture = env::var("GO_DESKTOP_HYBRID_FIXTURE").context("set GO_DESKTOP_HYBRID_FIXTURE")?;
    let mut config=wasmtime::Config::new();
    config.cranelift_opt_level(wasmtime::OptLevel::None);
    let engine=wasmtime::Engine::new(&config)?;
    let module=Reactor::compile_with_engine(&engine,&fs::read(wasm)?)?;
    let mut r = Reactor::open_native_hybrid(
        &module,
        Options {
            queue_capacity: 101,
            max_pixels: 100000,
            allow_trusted_none: true,
            ..Options::default()
        },
        NativeFeatures::default(),
    )?;
    let mut child = Command::new(peer)
        .arg(&fixture)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()?;
    let mut stdin = child.stdin.take().context("fixture stdin")?;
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
    let result = (|| -> Result<()> {
        let mut incoming = Vec::new();
        let mut all = Vec::new();
        let deadline = Instant::now() + Duration::from_secs(30);
        for k in 0..4 {
            let p = loop {
                if let Some(p) = r.next_native_visual()? {
                    break p;
                }
                let mut b = [0; 37];
                let n = r.drain(&mut b)?;
                if n > 0 {
                    stdin.write_all(&b[..n])?;
                    stdin.flush()?;
                }
                if incoming.is_empty() {
                    if let Ok(v) = rx.try_recv() {
                        incoming = v;
                    }
                }
                if !incoming.is_empty() {
                    let accepted = r.feed(&incoming)?;
                    incoming.drain(..accepted);
                }
                r.step()?;
                ensure!(
                    r.queue()?.status != Status::Failed,
                    "guest failure {}",
                    r.last_error()?
                );
                ensure!(Instant::now() < deadline, "visual timeout");
                thread::sleep(Duration::from_millis(1));
            };
            match p {
                NativeVisualUpdate::Region {..} => anyhow::bail!("unexpected ROI in legacy hybrid test"),
                NativeVisualUpdate::Lossless { frame,reset } => {
                    ensure!(k==0||k==3,"out of order exact frame");
                    ensure!(reset && frame.info.width==320 && frame.info.height==180 && frame.info.sequence==if k==0{1}else{3},"exact metadata");
                    let color=if k==0{[20,40,60,255]}else{[110,35,175,255]};
                    ensure!(frame.bgra.chunks_exact(4).all(|p|p==color),"incorrect BGRA repair");
                }
                NativeVisualUpdate::H264(p) => {
                    ensure!((k==1||k==2)&&p.sequence==(k as u64)+1&&p.reset==(k==1)&&p.width==320&&p.height==180,"video order");
                    all.extend(p.annex_b);
                }
            }
        }
        ensure!(
            all == fs::read(fixture)?,
            "encoded Annex-B did not roundtrip exactly"
        );
        println!(
            "PASS Rust native hybrid: actual Go WASI reactor / real Session stdio, exact BGRA, real IDR/delta, same-seq exact repair"
        );
        Ok(())
    })();
    drop(stdin);
    let _ = child.kill();
    let _ = child.wait();
    drop(rx);
    let _ = reader.join();
    result
}
