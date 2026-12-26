use anyhow::{Context, Result, ensure};
use std::{
    env, fs,
    io::{Read, Write},
    process::{Command, Stdio},
    sync::mpsc,
    thread,
    time::{Duration, Instant},
};
use go_desktop_wasi::{NativeFeatures, Options, Reactor, Status};
#[test]
fn real_direct_video_packets() -> Result<()> {
    let wasm = env::var("GO_DESKTOP_WASI_PATH").context("set GO_DESKTOP_WASI_PATH")?;
    let peer = env::var("GO_DESKTOP_VIDEO_PEER").context("set GO_DESKTOP_VIDEO_PEER")?;
    let fixture = env::var("GO_DESKTOP_VIDEO_FIXTURE").context("set GO_DESKTOP_VIDEO_FIXTURE")?;
    let module = Reactor::compile(&fs::read(wasm)?)?;
    let mut r = Reactor::open_native_video(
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
        let deadline = Instant::now() + Duration::from_secs(15);
        for k in 1..=2 {
            let p = loop {
                if let Some(p) = r.next_native_video()? {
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
                ensure!(Instant::now() < deadline, "video timeout");
                thread::sleep(Duration::from_millis(1));
            };
            ensure!(
                p.sequence == k && p.width == 320 && p.height == 180 && p.reset == (k == 1),
                "packet metadata"
            );
            all.extend(p.annex_b);
        }
        ensure!(
            all == fs::read(fixture)?,
            "encoded Annex-B did not roundtrip exactly"
        );
        println!(
            "PASS Rust native video: actual Go WASI reactor / real Session stdio, two exact Annex-B packets"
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
