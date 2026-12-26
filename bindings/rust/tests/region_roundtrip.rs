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
fn real_direct_region_visual() -> Result<()> {
    let wasm = env::var("GO_DESKTOP_WASI_PATH").context("set GO_DESKTOP_WASI_PATH")?;
    let peer = env::var("GO_DESKTOP_REGION_PEER").context("set GO_DESKTOP_REGION_PEER")?;
    let fixture = env::var("GO_DESKTOP_REGION_FIXTURE").context("set GO_DESKTOP_REGION_FIXTURE")?;
    let mut config=wasmtime::Config::new();
    config.cranelift_opt_level(wasmtime::OptLevel::None);
    let engine=wasmtime::Engine::new(&config)?;
    let module=Reactor::compile_with_engine(&engine,&fs::read(wasm)?)?;
    let mut r = Reactor::open_native_region(
        &module,
        Options {
            queue_capacity: 101,
            max_pixels: 500000,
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
                NativeVisualUpdate::Lossless {frame,reset}=>{
                    ensure!((k==0||k==3)&&reset,"exact transition");
                    let seq=if k==0{1}else{3};
                    ensure!(frame.info.sequence==seq&&frame.info.width==640&&frame.info.height==384,"exact metadata");
                    verify(&frame.bgra,seq as usize,false)?;
                }
                NativeVisualUpdate::Region {frame,region,video}=>{
                    ensure!((k==1||k==2)&&frame.info.sequence==k as u64+1&&video.sequence==frame.info.sequence&&video.reset==(k==1),"ROI order");
                    ensure!(region.x==128&&region.y==96&&region.width==320&&region.height==192&&video.width==320&&video.height==192,"ROI metadata");
                    verify(&frame.bgra,k+1,true)?;
                    all.extend(video.annex_b);
                }
                NativeVisualUpdate::H264(_) => anyhow::bail!("unexpected whole-frame video"),
            }
        }
        ensure!(
            all == fs::read(fixture)?,
            "encoded Annex-B did not roundtrip exactly"
        );
        println!(
            "PASS Rust native ROI: exact outside, real H264 IDR/delta, same-sequence exact repair"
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

fn verify(bgra:&[u8],seq:usize,region:bool)->Result<()>{
 ensure!(bgra.len()==640*384*4,"frame length");
 for y in 0usize..384 {for x in 0usize..640{
  let mut p=[35,26,20,255];
  if y<48{p=[57,41,31,255]}
  else if x<96{p=[46,35,26,255]}
  else if x>470&&y>96&&y<288{p=[70,54,38,255]}
  else if (128..448).contains(&x)&&(96..288).contains(&y){
    p=if seq==1||region{[20,25,30,255]}else{let xx=x-128;let yy=y-96;[((xx+seq*19)^yy)as u8,(yy*2+seq*31)as u8,(xx/2+yy/3+seq*15)as u8,255]};
  }
  if (16..32).contains(&x)&&(12..28).contains(&y){p=[(seq*60)as u8,(240-seq*40)as u8,50,255]}
  if (16..80).contains(&x)&&(72..320).contains(&y)&&y%32<8{p=[94,74,59,255]}
  if (480..600).contains(&x)&&(112..270).contains(&y)&&y%24<6{p=[153,130,92,255]}
  let i=(y*640+x)*4;ensure!(bgra[i..i+4]==p,"exact background mismatch at {x},{y}");
 }}
 Ok(())
}
