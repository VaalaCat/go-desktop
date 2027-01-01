use anyhow::{Result, ensure};
use go_desktop_wasi::{NativeExtensionFeatures, NativeFeatures, NativeLane, NativeLaneOptions, NativeVisualMode, NativePreviewUpdate, NativeVisualUpdateV2, Options, PresentationStage, Reactor, Role, Status};
use std::{env,fs,time::{Duration,Instant}};

struct Link { bytes: [u8;4096], at:usize,end:usize }
impl Default for Link {fn default()->Self{Self{bytes:[0;4096],at:0,end:0}}}
impl Link{
    fn pump(&mut self,l:NativeLane,from:&mut Reactor,to:&mut Reactor)->Result<()>{
        if self.at==self.end{self.at=0;self.end=from.drain_native_lane(l,&mut self.bytes)?;}
        if self.at<self.end{self.at+=to.feed_native_lane(l,&self.bytes[self.at..self.end])?;}
        Ok(())
    }
}
struct Pair {server:Reactor,client:Reactor,links:[Link;4],preview_bytes:usize}
impl Pair{
    fn pump(&mut self,pictures:bool)->Result<()>{
        self.links[0].pump(NativeLane::Control,&mut self.client,&mut self.server)?;
        self.links[1].pump(NativeLane::Control,&mut self.server,&mut self.client)?;
        self.pump_preview()?;
        if pictures{
            self.links[2].pump(NativeLane::Picture,&mut self.client,&mut self.server)?;
            self.links[3].pump(NativeLane::Picture,&mut self.server,&mut self.client)?;
        }
        self.server.step()?;self.client.step()?;
        ensure!(self.client.queue()?.status!=Status::Failed,"guest session failed");
        Ok(())
    }
    fn pump_preview(&mut self)->Result<()>{
            let mut buf=vec![0;256*1024];
            for _ in 0..256{
                let n=self.server.drain_native_lane(NativeLane::Preview,&mut buf)?;
                if n==0{break}
                self.preview_bytes+=n;
                let got=self.client.feed_native_lane(NativeLane::Preview,&buf[..n])?;
                ensure!(got==0||got==n);
            }
        Ok(())
    }
    fn next(&mut self)->Result<(NativeVisualUpdateV2,Option<NativePreviewUpdate>)>{
        let start=Instant::now();
        loop{
            let preview=self.client.next_native_preview()?;
            if let Some(v)=self.client.next_native_visual_v2()?{return Ok((v,preview))}
            self.pump(true)?;ensure!(start.elapsed()<Duration::from_secs(20),"visual timeout");
        }
    }
}
fn noisy(seed:u32)->Vec<u8>{
    let mut n=seed;let mut p=vec![0;480*320*4];
    for v in p.chunks_exact_mut(4){n^=n<<13;n^=n>>17;n^=n<<5;v.copy_from_slice(&[n as u8,(n>>8) as u8,(n>>16) as u8,255]);}
    p
}
#[test]
fn real_native_lanes_raster_and_repair()->Result<()>{
    let path=env::var("GO_DESKTOP_WASI_PATH")?;
    let mut cfg=wasmtime::Config::new();cfg.cranelift_opt_level(wasmtime::OptLevel::None);
    let engine=wasmtime::Engine::new(&cfg)?;
    let module=Reactor::compile_with_engine(&engine,&fs::read(path)?)?;
    let options=Options{queue_capacity:4096,max_pixels:480*320,allow_trusted_none:true,..Options::default()};
    let features=NativeFeatures{input:true,..NativeFeatures::default()};
    let lanes=NativeLaneOptions{picture_capacity:65536,preview_capacity:262144,allow_jpeg:true};
    let server=Reactor::open_native_lanes(&module,Role::Server{width:480,height:320},options,features,NativeVisualMode::Hybrid,&[],NativeExtensionFeatures::default(),lanes)?;
    let client=Reactor::open_native_lanes(&module,Role::Client,options,features,NativeVisualMode::Hybrid,&[],NativeExtensionFeatures::default(),lanes)?;
    let mut p=Pair{server,client,links:std::array::from_fn(|_|Link::default()),preview_bytes:0};
    ensure!(matches!(p.next()?.0,NativeVisualUpdateV2::Lossless{..}));
    let id=p.client.last_native_visual_delivery_id()?;ensure!(id!=0);
    p.client.report_native_presentation(id,PresentationStage::Submitted)?;
    p.client.report_native_presentation(id,PresentationStage::Presented)?;
    let mut mixed=noisy(1);
    for y in 0..128 {for x in 0..128 {let i=(y*480+x)*4; mixed[i..i+4].copy_from_slice(if y%13<8&&x%11<3{&[210,130,34,255]}else{&[24,32,40,255]});}}
    p.server.publish_frame(480,320,&mixed)?;
    let start=Instant::now();
    while p.server.native_lane_info(NativeLane::Picture)?.unwrap().output_ready==0{p.pump(false)?;ensure!(start.elapsed()<Duration::from_secs(5))}
    for i in 0..96 {
        p.client.send_key(100+i/2,i%2==0)?;
        let start=Instant::now();
        loop{
            if let Some(event)=p.server.next_input()?{ensure!(event.keysym==100+i/2&&event.down==(i%2==0));break}
            p.pump(false)?;ensure!(start.elapsed()<Duration::from_secs(5),"input stalled");
        }
    }
    let start=Instant::now();
    loop {
        if let Some(v)=p.client.next_native_preview()?{ensure!(v.tiles.iter().any(|t|t.codec==go_desktop_wasi::RasterCodec::Png)&&v.tiles.iter().any(|t|t.codec==go_desktop_wasi::RasterCodec::Jpeg));break}
        p.pump(false)?;ensure!(start.elapsed()<Duration::from_secs(5),"independent overlay timeout");
    }
    ensure!(p.preview_bytes>0);
    let (v,overlay)=p.next()?;
    match v {
        NativeVisualUpdateV2::Lossless{frame,..}=>ensure!(frame.bgra==mixed),
        _=>anyhow::bail!("expected exact picture"),
    }
    ensure!(overlay.is_some_and(|v|!v.clear.is_empty()),"missing overlay clear");
    Ok(())
}
