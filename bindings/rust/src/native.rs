//! Explicit direct Session extensions. No new RFB wire message or native
//! GPU pointer crosses the guest boundary.
use super::*;

pub(super) const MAX_CLIPBOARD: usize = 8 << 20;

#[derive(Clone, Copy, Debug, Default)]
pub struct NativeFeatures {
    pub cursor: bool,
    pub clipboard: bool,
    pub input: bool,
    /// Explicit server capability mask (1 pixel, 2 wheel120); client negotiates both.
    pub scroll_units: u8,
}
impl NativeFeatures {
    pub(super) fn bits(self) -> u32 {
        u32::from(self.cursor) | u32::from(self.clipboard) << 1 | u32::from(self.input) << 2 | u32::from(self.scroll_units & 3) << 6
    }
}
/// Separate explicit extension offers; actual permission is negotiated.
#[derive(Clone,Copy,Debug,Default,PartialEq,Eq)]
pub struct NativeExtensionFeatures{
    pub files:bool,
    pub semantic:bool,
    pub semantic_actions:bool,
    pub virtual_outputs:bool,
    pub virtual_output_management:bool,
}
impl NativeExtensionFeatures{
    pub(super) fn bits(self)->u32{
        u32::from(self.files)|u32::from(self.semantic)<<1|u32::from(self.semantic_actions)<<2|u32::from(self.virtual_outputs)<<3|u32::from(self.virtual_output_management)<<4
    }
    fn from_bits(v:u32)->Self{Self{files:v&1!=0,semantic:v&2!=0,semantic_actions:v&4!=0,virtual_outputs:v&8!=0,virtual_output_management:v&16!=0}}
}
#[repr(u8)]
#[derive(Clone,Copy,Debug,PartialEq,Eq)]
pub enum NativeVisualMode{Exact=0,Video=1,Hybrid=2,Region=3}

#[derive(Clone, Copy, Debug, Default)]
pub struct NativeLaneOptions {
    pub picture_capacity: u32,
    pub preview_capacity: u32,
    pub allow_jpeg: bool,
}
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
#[repr(u32)]
pub enum NativeLane { Control=0, Picture=1, Preview=2 }
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct NativeLaneInfo {
    pub input_free: u32,
    /// Preview: the next datagram's size, never a stream byte count.
    pub output_ready: u32,
    pub input_ended: bool,
    pub closed: bool,
}
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum RasterCodec { Jpeg, Png }
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NativeRasterTile {
    pub region: NativeRegion,
    pub codec: RasterCodec,
    pub data: Vec<u8>,
}
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NativeRasterUpdate {
    pub sequence: u64,
    pub width: u32,
    pub height: u32,
    pub tiles: Vec<NativeRasterTile>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NativePreviewUpdate {
    pub sequence: u64,
    pub width: u32,
    pub height: u32,
    pub reset: bool,
    pub clear: Vec<NativeRegion>,
    pub tiles: Vec<NativeRasterTile>,
}

#[derive(Clone,Debug,PartialEq,Eq)]
pub struct NativeExtensionResult{
    /// UTF-8 JSON completion with ok, optional value and error.
    pub metadata:String,
    /// Binary file chunk; separate from JSON, no base64 expansion.
    pub data:Vec<u8>,
}
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct ClipboardContent {
    pub text: String,
    /// Encoded PNG, not raw framebuffer bytes.
    pub png: Vec<u8>,
}
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NativeClipboard {
    pub sequence: u64,
    pub content: ClipboardContent,
}
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum NativeInput {
    Scroll(NativeScroll),
    Keysym { keysym: u32, down: bool },
    Pointer { x: u32, y: u32, buttons: u8 },
    PhysicalKey { usage: u16, down: bool },
    Text(String),
    Clipboard(ClipboardContent),
}
#[repr(u32)]
#[derive(Clone,Copy,Debug,PartialEq,Eq)]
pub enum NativeScrollUnit { Pixels=1, Wheel120=2 }
impl NativeScrollUnit {
    fn from_id(id:u32)->Result<Self> {
        match id {1=>Ok(Self::Pixels),2=>Ok(Self::Wheel120),_=>bail!("invalid scroll unit")}
    }
}
#[derive(Clone,Copy,Debug,PartialEq,Eq)]
pub struct NativeScroll {
    pub x:u32, pub y:u32, pub unit:NativeScrollUnit,
    pub dx:i32, pub dy:i32, pub frame_width:u32, pub frame_height:u32, pub end:bool,
}
/// One complete H.264 Annex-B packet; sequence preserves all 64 bits.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NativeVideoPacket {
    pub sequence: u64,
    pub width: u32,
    pub height: u32,
    pub reset: bool,
    pub annex_b: Vec<u8>,
}
/// Exactly one ordered visual update. A lossless frame replaces any prior
/// lossy rendering; a video packet must be passed to the decoder in order.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct NativeRegion { pub x:u32, pub y:u32, pub width:u32, pub height:u32 }
pub enum NativeVisualUpdate {
    Lossless { frame: Frame, reset: bool },
    H264(NativeVideoPacket),
    Region {frame:Frame, region:NativeRegion, video:NativeVideoPacket},
}
/// Public direct Session codec IDs (not RFB encoding IDs).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
#[repr(u32)]
pub enum VideoCodec { H264=1, H265=2, Av1=3, Vp8=4, Vp9=5 }
impl VideoCodec {
    fn from_id(id:u32)->Result<Self>{
        Ok(match id{1=>Self::H264,2=>Self::H265,3=>Self::Av1,4=>Self::Vp8,5=>Self::Vp9,_=>bail!("invalid video codec {id}")})
    }
}
pub(super) fn codec_mask(codecs:&[VideoCodec])->Result<u32>{
    ensure!(!codecs.is_empty()&&codecs.len()<=5,"missing or excessive video codec offer");
    let mut mask=0;
    for c in codecs{
        let b=1u32<<(*c as u32-1);
        ensure!(mask&b==0,"duplicate video codec");
        mask|=b;
    }
    Ok(mask)
}
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NativeVideoPacketV2 {
    pub sequence:u64,
    pub width:u32,
    pub height:u32,
    pub reset:bool,
    pub codec:VideoCodec,
    pub config:Vec<u8>,
    pub data:Vec<u8>,
    pub pts:i64,
    /// Zero only for legacy H264 packets (timestamps unavailable).
    pub time_scale:u32,
    pub keyframe:bool,
}
pub enum NativeVisualUpdateV2 {
    Lossless { frame:Frame, reset:bool },
    Video(NativeVideoPacketV2),
    Region { frame:Frame, region:NativeRegion, video:NativeVideoPacketV2 },
    Raster(NativeRasterUpdate),
}
#[derive(Clone, Copy)]
struct CodecMeta {codec:VideoCodec,config:u32,data:u32,pts:i64,scale:u32,key:bool}
fn parse_codec_meta(meta:&[u8], bytes:u32,reset:bool)->Result<CodecMeta>{
    let codec=VideoCodec::from_id(u32_at(meta,0))?;
    let config=u32_at(meta,4);let data=u32_at(meta,8);let scale=u32_at(meta,12);
    let pts=u64_at(meta,16) as i64;
    let key=u32_at(meta,24);
    ensure!(data>0&&config.checked_add(data)==Some(bytes)&&bytes<=16<<20&&key<=1&&u32_at(meta,28)==0,"invalid video payload metadata");
    if scale==0{
        ensure!(codec==VideoCodec::H264&&config==0&&pts==0,"missing time scale");
    }else{
        ensure!(scale<=i32::MAX as u32&&pts>=0&&(!reset||key==1)&&(config==0||reset),"invalid video timing/configuration metadata");
    }
    Ok(CodecMeta{codec,config,data,pts,scale,key:key==1})
}
fn make_packet(c:CodecMeta,sequence:u64,width:u32,height:u32,reset:bool,mut bytes:Vec<u8>)->NativeVideoPacketV2{
    let data=bytes.split_off(c.config as usize);
    debug_assert_eq!(data.len(),c.data as usize);
    NativeVideoPacketV2{sequence,width,height,reset,codec:c.codec,config:bytes,data,pts:c.pts,time_scale:c.scale,keyframe:c.key}
}
/// Distinguish submitting a draw from observing actual presentation.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum PresentationStage { Submitted=2, Presented=3 }

pub(super) struct NativeExports {
    physical: TypedFunc<(u32, u32, u32), i32>,
    scroll_units:Option<TypedFunc<u32,u32>>,
    send_scroll:Option<TypedFunc<(u32,u32,u32,u32,i32,i32,u32,u32,u32),i32>>,
    last_scroll:Option<TypedFunc<(u32,u32),i32>>,
    text: TypedFunc<(u32, u32, u32), i32>,
    set_clipboard: TypedFunc<(u32, u32, u32, u32, u32), i32>,
    publish_clipboard: TypedFunc<(u32, u32, u32, u32, u32), i32>,
    clipboard: TypedFunc<(u32, u32, u32, u32, u32, u32), i32>,
    input_png_size: TypedFunc<u32, i32>,
    input_png_copy: TypedFunc<(u32, u32, u32), i32>,
    video_copy: Option<TypedFunc<(u32, u32, u32, u32), i32>>,
    visual_copy: Option<TypedFunc<(u32,u32,u32,u32),i32>>,
    visual_copy_v2: Option<TypedFunc<(u32,u32,u32,u32),i32>>,
    video_copy_v2: Option<TypedFunc<(u32,u32,u32,u32),i32>>,
    visual_copy_v3: Option<TypedFunc<(u32,u32,u32,u32),i32>>,
    visual_delivery_id: Option<TypedFunc<u32,u32>>,
    report_presentation: Option<TypedFunc<(u32,u32,u32),i32>>,
    extension_features:Option<TypedFunc<u32,u32>>,
    extension_begin:Option<TypedFunc<(u32,u32,u32,u32,u32),i32>>,
    extension_copy:Option<TypedFunc<(u32,u32,u32,u32,u32,u32),i32>>,
    lane_feed:Option<TypedFunc<(u32,u32,u32,u32),i32>>,
    lane_drain:Option<TypedFunc<(u32,u32,u32,u32),i32>>,
    lane_info:Option<TypedFunc<(u32,u32,u32),i32>>,
    lane_end:Option<TypedFunc<(u32,u32),i32>>,
    raster_copy:Option<TypedFunc<(u32,u32,u32,u32),i32>>,
    preview_copy:Option<TypedFunc<(u32,u32,u32,u32),i32>>,
}
impl NativeExports {
    pub(super) fn load(i: &Instance, s: &mut Store<State>) -> Result<Self> {
        macro_rules! f {
            ($name:literal) => {
                i.get_typed_func(&mut *s, $name)?
            };
        }
        Ok(Self {
            physical: f!("gd_send_physical_key"),
            scroll_units:i.get_typed_func(&mut *s,"gd_native_scroll_units").ok(),
            send_scroll:i.get_typed_func(&mut *s,"gd_native_send_scroll").ok(),
            last_scroll:i.get_typed_func(&mut *s,"gd_native_last_scroll").ok(),
            text: f!("gd_type_text"),
            set_clipboard: f!("gd_native_set_clipboard"),
            publish_clipboard: f!("gd_native_publish_clipboard"),
            clipboard: f!("gd_native_clipboard_copy"),
            input_png_size: f!("gd_native_input_png_size"),
            input_png_copy: f!("gd_native_input_png_copy"),
            // P11 guests remain valid for open_native.
            video_copy: i.get_typed_func(&mut *s, "gd_native_video_copy").ok(),
            visual_copy:i.get_typed_func(&mut *s,"gd_native_visual_copy").ok(),
            visual_copy_v2:i.get_typed_func(&mut *s,"gd_native_visual_copy_v2").ok(),
            video_copy_v2:i.get_typed_func(&mut *s,"gd_native_video_copy_v2").ok(),
            visual_copy_v3:i.get_typed_func(&mut *s,"gd_native_visual_copy_v3").ok(),
            visual_delivery_id:i.get_typed_func(&mut *s,"gd_native_visual_delivery_id").ok(),
            report_presentation:i.get_typed_func(&mut *s,"gd_native_report_presentation").ok(),
            extension_features:i.get_typed_func(&mut *s,"gd_native_extension_features").ok(),
            extension_begin:i.get_typed_func(&mut *s,"gd_native_extension_begin").ok(),
            extension_copy:i.get_typed_func(&mut *s,"gd_native_extension_copy").ok(),
            lane_feed:i.get_typed_func(&mut *s,"gd_native_lane_feed").ok(),
            lane_drain:i.get_typed_func(&mut *s,"gd_native_lane_drain").ok(),
            lane_info:i.get_typed_func(&mut *s,"gd_native_lane_info").ok(),
            lane_end:i.get_typed_func(&mut *s,"gd_native_lane_end").ok(),
            raster_copy:i.get_typed_func(&mut *s,"gd_native_raster_copy").ok(),
            preview_copy:i.get_typed_func(&mut *s,"gd_native_preview_copy").ok(),
        })
    }
}
impl Reactor {
    /// True only for handles opened explicitly as Direct Session.
    pub fn is_native(&self) -> bool {
        self.native.is_some()
    }
    fn native_exports(&self) -> Result<&NativeExports> {
        self.native.as_ref().context("requires open_native")
    }
    fn png_payload(&mut self, n: u32) -> Result<u32> {
        if n == 0 {
            return Ok(0);
        }
        if n > self.native_png_capacity {
            if self.native_png != 0 {
                self.f.free.call(&mut self.store, self.native_png)?;
                self.native_png = 0;
                self.native_png_capacity = 0;
            }
            let p = self.f.alloc.call(&mut self.store, n)?;
            ensure!(p != 0, "guest PNG allocation rejected");
            self.native_png = p;
            self.native_png_capacity = n;
        }
        Ok(self.native_png)
    }
    /// Current negotiated optional extension features.
    pub fn native_extension_features(&mut self)->Result<NativeExtensionFeatures>{
        let f=self.native_exports()?.extension_features.clone().context("guest lacks extension ABI")?;
        let bits=f.call(&mut self.store,self.session)?;
        ensure!(bits<=31,"invalid extension feature bits");
        Ok(NativeExtensionFeatures::from_bits(bits))
    }
    /// Start one bounded async RPC; continue driving transport and poll the
    /// result. Generation/offset in request JSON use decimal strings.
    pub fn begin_native_extension(&mut self,metadata:&str,data:&[u8])->Result<()>{
        ensure!(!metadata.is_empty()&&metadata.len()<=64<<10&&data.len()<=64<<10,"extension request size");
        let f=self.native_exports()?.extension_begin.clone().context("guest lacks extension ABI")?;
        let j=self.payload(metadata.len() as u32)?;
        let d=self.png_payload(data.len() as u32)?;
        self.memory.write(&mut self.store,j as usize,metadata.as_bytes())?;
        if !data.is_empty(){self.memory.write(&mut self.store,d as usize,data)?;}
        ensure!(f.call(&mut self.store,(self.session,j,metadata.len() as u32,d,data.len() as u32))?==0,"extension request rejected or busy");
        Ok(())
    }
    /// Retrieve one completion; no consumption when caller memory is short.
    pub fn next_native_extension(&mut self)->Result<Option<NativeExtensionResult>>{
        let f=self.native_exports()?.extension_copy.clone().context("guest lacks extension ABI")?;
        let r=f.call(&mut self.store,(self.session,0,0,0,0,self.meta))?;
        if r==0{return Ok(None);}
        ensure!(r == -2,"extension query rejected");
        let meta=self.read_meta()?;
        let jn=u32_at(&meta,0);let dn=u32_at(&meta,4);
        ensure!(jn>0&&jn<=128<<10&&dn<=64<<10,"extension output size");
        let j=self.payload(jn)?;let d=self.png_payload(dn)?;
        ensure!(f.call(&mut self.store,(self.session,j,jn,d,dn,self.meta))?==1,"extension copy rejected");
        let actual=self.read_meta()?;
        ensure!(actual[..8]==meta[..8],"extension metadata changed");
        let metadata=self.read_text(j,jn as usize)?;
        let mut data=vec![0;dn as usize];
        if dn>0{self.memory.read(&self.store,d as usize,&mut data)?;}
        Ok(Some(NativeExtensionResult{metadata,data}))
    }
    /// Retrieve the next packet without dropping a dependency on short buffer.
    /// Continue driving feed/drain and decoding each returned packet in order.
    pub fn next_native_video(&mut self) -> Result<Option<NativeVideoPacket>> {
        if self.queue()?.status == Status::Connecting {
            return Ok(None);
        }
        let f = self
            .native_exports()?
            .video_copy
            .clone()
            .context("guest has no video packet ABI")?;
        let r = f.call(&mut self.store, (self.session, 0, 0, self.meta))?;
        if r == 0 {
            return Ok(None);
        }
        ensure!(r == -2, "video packet query rejected");
        let meta = self.read_meta()?;
        let n = u32_at(&meta, 20);
        let sequence = u64_at(&meta, 0);
        let width = u32_at(&meta, 8);
        let height = u32_at(&meta, 12);
        let reset = u32_at(&meta, 16);
        ensure!(
            n > 0
                && n <= 16 << 20
                && sequence > 0
                && width > 0
                && height > 0
                && u64::from(width) * u64::from(height) <= u64::from(self.max_pixels)
                && reset <= 1,
            "invalid video packet metadata"
        );
        let p = self.payload(n)?;
        ensure!(
            f.call(&mut self.store, (self.session, p, n, self.meta))? == 1,
            "video packet copy rejected"
        );
        let actual = self.read_meta()?;
        ensure!(actual[..24] == meta[..24], "video packet metadata changed");
        let mut annex_b = vec![0; n as usize];
        self.memory.read(&self.store, p as usize, &mut annex_b)?;
        Ok(Some(NativeVideoPacket {
            sequence,
            width,
            height,
            reset: reset == 1,
            annex_b,
        }))
    }
    /// Consume one exact BGRA snapshot or one Annex-B access unit.
    /// A short buffer query does not consume the update or refill the request window.
    pub fn next_native_visual(&mut self)->Result<Option<NativeVisualUpdate>> {
        if self.queue()?.status==Status::Connecting{return Ok(None)}
        let exports=self.native_exports()?;
        let v2=exports.visual_copy_v2.is_some();
        let f=exports.visual_copy_v2.clone().or_else(||exports.visual_copy.clone()).context("guest has no hybrid visual ABI")?;
        let r=f.call(&mut self.store,(self.session,0,0,self.meta))?;
        if r==0{return Ok(None)}
        ensure!(r==-2,"visual query rejected");
        let meta=self.read_meta()?;
        let sequence=u64_at(&meta,0);
        let mode=u32_at(&meta,8);
        let width=u32_at(&meta,12);
        let height=u32_at(&meta,16);
        let stride=u32_at(&meta,20);
        let reset=u32_at(&meta,24);
        let n=u32_at(&meta,28);
        ensure!(sequence>0&&reset<=1&&width>0&&height>0&&width<=65535&&height<=65535&&u64::from(width)*u64::from(height)<=u64::from(self.max_pixels),"invalid visual metadata");
        match mode{
            1=>ensure!(size(width,height,stride,self.max_pixels)?==n,"invalid BGRA size"),
            2=>ensure!(stride==0&&n>0&&n<=16<<20,"invalid Annex-B size"),
            3=>{
                ensure!(v2,"region requires visual ABI v2");
                let x=u32_at(&meta,32);let y=u32_at(&meta,36);
                let w=u32_at(&meta,40);let h=u32_at(&meta,44);
                let frame_bytes=u32_at(&meta,48);let video_bytes=u32_at(&meta,52);
                ensure!(w>0&&h>0&&w%2==0&&h%2==0&&x.checked_add(w).is_some_and(|v|v<=width)&&y.checked_add(h).is_some_and(|v|v<=height)&&!(w==width&&h==height)&&frame_bytes==size(width,height,stride,self.max_pixels)?&&video_bytes>0&&video_bytes<=16<<20&&frame_bytes.checked_add(video_bytes)==Some(n),"invalid ROI metadata");
            },
            _=>bail!("unknown visual mode"),
        }
        let p=self.payload(n)?;
        ensure!(f.call(&mut self.store,(self.session,p,n,self.meta))?==1,"visual copy rejected");
        let actual=self.read_meta()?;
        let metadata_len=if v2{56}else{32};
        ensure!(actual[..metadata_len]==meta[..metadata_len],"visual metadata changed");
        let mut bytes=vec![0;n as usize];
        self.memory.read(&self.store,p as usize,&mut bytes)?;
        Ok(Some(if mode==1{
            NativeVisualUpdate::Lossless {frame:Frame{info:FrameInfo{width,height,stride,sequence},bgra:bytes},reset:reset==1}
        }else if mode==2{
            NativeVisualUpdate::H264(NativeVideoPacket{sequence,width,height,reset:reset==1,annex_b:bytes})
        }else{
            let region=NativeRegion{x:u32_at(&meta,32),y:u32_at(&meta,36),width:u32_at(&meta,40),height:u32_at(&meta,44)};
            let video=NativeVideoPacket{sequence,width:region.width,height:region.height,reset:reset==1,annex_b:bytes.split_off(u32_at(&meta,48) as usize)};
            NativeVisualUpdate::Region{frame:Frame{info:FrameInfo{width,height,stride,sequence},bgra:bytes},region,video}
        }))
    }
    /// Atomically retrieve the next complete multi-codec access unit.
    /// Legacy H264 also works through the new ABI (time_scale=0).
    pub fn next_native_video_v2(&mut self)->Result<Option<NativeVideoPacketV2>>{
        if self.queue()?.status==Status::Connecting{return Ok(None)}
        let f=self.native_exports()?.video_copy_v2.clone().context("guest has no multi-codec video ABI")?;
        let r=f.call(&mut self.store,(self.session,0,0,self.meta))?;
        if r==0{return Ok(None)}ensure!(r==-2,"video packet query rejected");
        let meta=self.read_meta()?;
        let sequence=u64_at(&meta,0);let width=u32_at(&meta,8);let height=u32_at(&meta,12);
        let reset=u32_at(&meta,16);let n=u32_at(&meta,20);
        ensure!(sequence>0&&reset<=1&&width>0&&height>0&&width<=65535&&height<=65535&&u64::from(width)*u64::from(height)<=u64::from(self.max_pixels),"invalid video geometry");
        let c=parse_codec_meta(&meta[24..56],n,reset==1)?;
        let p=self.payload(n)?;
        ensure!(f.call(&mut self.store,(self.session,p,n,self.meta))?==1,"video packet copy rejected");
        let actual=self.read_meta()?;
        ensure!(actual[..56]==meta[..56],"video metadata changed");
        let mut bytes=vec![0;n as usize];self.memory.read(&self.store,p as usize,&mut bytes)?;
        Ok(Some(make_packet(c,sequence,width,height,reset==1,bytes)))
    }
    /// Feed a reliable prefix (retain suffix), or one entire Preview
    /// datagram (drop on zero; never retry stale optional packets).
    pub fn feed_native_lane(&mut self,lane:NativeLane,bytes:&[u8])->Result<usize>{
        let f=self.native_exports()?.lane_feed.clone().context("guest lacks lane ABI")?;
        if lane==NativeLane::Preview{ensure!(!bytes.is_empty()&&bytes.len()<=256*1024,"invalid datagram")}
        let n=if lane==NativeLane::Preview{bytes.len()}else{bytes.len().min(TRANSFER as usize)};
        if n==0{return Ok(0)}
        let p=if n>TRANSFER as usize{self.payload(n as u32)?}else{self.transfer};
        self.memory.write(&mut self.store,p as usize,&bytes[..n])?;
        readable(f.call(&mut self.store,(self.session,lane as u32,p,n as u32))?,n,"feed lane")
    }
    /// Drain reliable bytes or one whole preview packet. The host must not
    /// drain a best-effort datagram into a transport that is already blocked.
    pub fn drain_native_lane(&mut self,lane:NativeLane,out:&mut[u8])->Result<usize>{
        let f=self.native_exports()?.lane_drain.clone().context("guest lacks lane ABI")?;
        let cap=out.len().min(if lane==NativeLane::Preview{256*1024}else{TRANSFER as usize});
        if cap==0{return Ok(0)}
        let p=if cap>TRANSFER as usize{self.payload(cap as u32)?}else{self.transfer};
        let n=readable(f.call(&mut self.store,(self.session,lane as u32,p,cap as u32))?,cap,"drain lane")?;
        self.memory.read(&self.store,p as usize,&mut out[..n])?;
        Ok(n)
    }
    pub fn native_lane_info(&mut self,lane:NativeLane)->Result<Option<NativeLaneInfo>>{
        let f=self.native_exports()?.lane_info.clone().context("guest lacks lane ABI")?;
        let r=f.call(&mut self.store,(self.session,lane as u32,self.meta))?;
        if r==-1{return Ok(None)}
        ensure!(r==0,"lane query failed");
        let m=self.read_meta()?;
        Ok(Some(NativeLaneInfo{input_free:u32_at(&m,0),output_ready:u32_at(&m,4),input_ended:u32_at(&m,8)!=0,closed:u32_at(&m,12)!=0}))
    }
    pub fn end_native_lane(&mut self,lane:NativeLane)->Result<()> {
        let f=self.native_exports()?.lane_end.clone().context("guest lacks lane ABI")?;
        ensure!(f.call(&mut self.store,(self.session,lane as u32))?==0,"lane end failed");Ok(())
    }
    fn next_native_raster(&mut self)->Result<Option<NativeRasterUpdate>>{
        let Some(f)=self.native_exports()?.raster_copy.clone() else{return Ok(None)};
        let r=f.call(&mut self.store,(self.session,0,0,self.meta))?;
        if r==0{return Ok(None)}ensure!(r==-2,"raster query rejected");
        let m=self.read_meta()?;
        let sequence=u64_at(&m,0);let width=u32_at(&m,8);let height=u32_at(&m,12);
        let count=u32_at(&m,16);let n=u32_at(&m,20);
        ensure!(sequence>0&&width>0&&height>0&&width<=65535&&height<=65535&&u64::from(width)*u64::from(height)<=u64::from(self.max_pixels),"invalid raster dimensions");
        ensure!(count>0&&n<=80<<20&&count<=n/25,"invalid raster length");
        let p=self.payload(n)?;
        ensure!(f.call(&mut self.store,(self.session,p,n,self.meta))?==1,"raster copy rejected");
        ensure!(self.read_meta()?[..24]==m[..24],"raster metadata changed");
        let mut bytes=vec![0;n as usize];self.memory.read(&self.store,p as usize,&mut bytes)?;
        let mut tail=&bytes[..];let mut tiles=Vec::with_capacity(count as usize);let mut area=0u64;
        for _ in 0..count{
            ensure!(tail.len()>=24,"truncated raster header");
            let region=NativeRegion{x:u32_at(tail,0),y:u32_at(tail,4),width:u32_at(tail,8),height:u32_at(tail,12)};
            ensure!(region.width>0&&region.height>0&&region.width<=1024&&region.height<=1024&&region.x.checked_add(region.width).is_some_and(|v|v<=width)&&region.y.checked_add(region.height).is_some_and(|v|v<=height),"invalid raster region");
            area+=u64::from(region.width)*u64::from(region.height);ensure!(area<=u64::from(width)*u64::from(height),"raster area exceeded");
            let codec=match u32_at(tail,16){1=>RasterCodec::Jpeg,2=>RasterCodec::Png,_=>bail!("invalid raster codec")};
            let n=u32_at(tail,20) as usize;tail=&tail[24..];
            ensure!(n>0&&n<=tail.len(),"truncated raster payload");
            tiles.push(NativeRasterTile{region,codec,data:tail[..n].to_vec()});tail=&tail[n..];
        }
        ensure!(tail.is_empty(),"trailing raster bytes");
        Ok(Some(NativeRasterUpdate{sequence,width,height,tiles}))
    }
    /// Take one transparent overlay update before copying the reliable visual.
    /// Discard async decodes when a later change clears or replaces their cell.
    pub fn next_native_preview(&mut self) -> Result<Option<NativePreviewUpdate>> {
        if self.queue()?.status == Status::Connecting { return Ok(None); }
        let Some(f) = self.native_exports()?.preview_copy.clone() else { return Ok(None) };
        let r = f.call(&mut self.store, (self.session,0,0,self.meta))?;
        if r == 0 { return Ok(None); }
        ensure!(r == -2, "preview query rejected");
        let m = self.read_meta()?;
        let (sequence,width,height) = (u64_at(&m,0),u32_at(&m,8),u32_at(&m,12));
        let (count,n,reset) = (u32_at(&m,16),u32_at(&m,20),u32_at(&m,24));
        ensure!(sequence>0 && width>0 && height>0 && n<=1<<20 && count<=n/24 && reset<=1,"invalid preview metadata");
        let p = self.payload(n.max(1))?;
        ensure!(f.call(&mut self.store,(self.session,p,n.max(1),self.meta))? == 1,"preview copy rejected");
        ensure!(self.read_meta()?[..28] == m[..28], "preview metadata changed");
        let mut bytes = vec![0;n as usize];
        self.memory.read(&self.store,p as usize,&mut bytes)?;
        let mut tail = &bytes[..];
        let mut out = NativePreviewUpdate{sequence,width,height,reset:reset==1,clear:Vec::new(),tiles:Vec::new()};
        for _ in 0..count {
            ensure!(tail.len()>=24,"truncated preview header");
            let region=NativeRegion{x:u32_at(tail,0),y:u32_at(tail,4),width:u32_at(tail,8),height:u32_at(tail,12)};
            let (codec,n)=(u32_at(tail,16),u32_at(tail,20) as usize);
            tail=&tail[24..];
            ensure!(n<=tail.len() && region.width>0 && region.height>0 && region.x.checked_add(region.width).is_some_and(|x|x<=width) && region.y.checked_add(region.height).is_some_and(|y|y<=height),"invalid preview tile");
            match (codec,n) {
                (0,0)=>out.clear.push(region),
                (1,1..)|(2,1..)=>out.tiles.push(NativeRasterTile{region,codec:if codec==1{RasterCodec::Jpeg}else{RasterCodec::Png},data:tail[..n].to_vec()}),
                _=>bail!("invalid preview codec"),
            }
            tail=&tail[n..];
        }
        ensure!(tail.is_empty(),"trailing preview bytes");
        Ok(Some(out))
    }

    /// Generic visual ABI; payload order is exact pixels, config, encoded data.
    pub fn next_native_visual_v2(&mut self)->Result<Option<NativeVisualUpdateV2>>{
        if self.queue()?.status==Status::Connecting{return Ok(None)}
        if let Some(r)=self.next_native_raster()?{return Ok(Some(NativeVisualUpdateV2::Raster(r)))}
        let f=self.native_exports()?.visual_copy_v3.clone().context("guest has no multi-codec visual ABI")?;
        let r=f.call(&mut self.store,(self.session,0,0,self.meta))?;
        if r==0{return Ok(None)}ensure!(r==-2,"visual query rejected");
        let meta=self.read_meta()?;
        let sequence=u64_at(&meta,0);let mode=u32_at(&meta,8);
        let width=u32_at(&meta,12);let height=u32_at(&meta,16);
        let stride=u32_at(&meta,20);let reset=u32_at(&meta,24);let n=u32_at(&meta,28);
        let region=NativeRegion{x:u32_at(&meta,32),y:u32_at(&meta,36),width:u32_at(&meta,40),height:u32_at(&meta,44)};
        let frame_bytes=u32_at(&meta,48);let video_bytes=u32_at(&meta,52);
        ensure!(sequence>0&&reset<=1&&width>0&&height>0&&width<=65535&&height<=65535&&u64::from(width)*u64::from(height)<=u64::from(self.max_pixels),"invalid visual geometry");
        ensure!(frame_bytes.checked_add(video_bytes)==Some(n)&&n<=80<<20,"invalid visual length");
        let c=match mode{
            1=>{
                ensure!(frame_bytes==size(width,height,stride,self.max_pixels)?&&video_bytes==0&&region.width==0&&region.height==0&&meta[56..88].iter().all(|v|*v==0),"invalid lossless metadata");
                None
            },
            2=>{
                ensure!(stride==0&&frame_bytes==0&&region.width==0&&region.height==0,"invalid video metadata");
                Some(parse_codec_meta(&meta[56..88],video_bytes,reset==1)?)
            },
            3=>{
                ensure!(region.width>0&&region.height>0&&region.width%2==0&&region.height%2==0&&region.x.checked_add(region.width).is_some_and(|v|v<=width)&&region.y.checked_add(region.height).is_some_and(|v|v<=height)&&!(region.width==width&&region.height==height)&&frame_bytes==size(width,height,stride,self.max_pixels)?,"invalid ROI metadata");
                Some(parse_codec_meta(&meta[56..88],video_bytes,reset==1)?)
            },
            _=>bail!("unknown visual mode"),
        };
        let p=self.payload(n)?;
        ensure!(f.call(&mut self.store,(self.session,p,n,self.meta))?==1,"visual copy rejected");
        let actual=self.read_meta()?;ensure!(actual[..88]==meta[..88],"visual metadata changed");
        let mut bytes=vec![0;n as usize];self.memory.read(&self.store,p as usize,&mut bytes)?;
        Ok(Some(match mode{
            1=>NativeVisualUpdateV2::Lossless{frame:Frame{info:FrameInfo{width,height,stride,sequence},bgra:bytes},reset:reset==1},
            2=>NativeVisualUpdateV2::Video(make_packet(c.unwrap(),sequence,width,height,reset==1,bytes)),
            _=>{
                let video=make_packet(c.unwrap(),sequence,region.width,region.height,reset==1,bytes.split_off(frame_bytes as usize));
                NativeVisualUpdateV2::Region{frame:Frame{info:FrameInfo{width,height,stride,sequence},bgra:bytes},region,video}
            }
        }))
    }
    /// Token of the last consumed reliable visual; zero for previews or an
    /// unnegotiated peer. Save it if rendering asynchronously.
    pub fn last_native_visual_delivery_id(&mut self) -> Result<u32> {
        let f = self.native_exports()?.visual_delivery_id.clone().context("guest lacks visual feedback ABI")?;
        Ok(f.call(&mut self.store, self.session)?)
    }

    /// Report a draw submission or actual presentation to the peer. Neither
    /// stage is inferred from the transport receiving the frame.
    pub fn report_native_presentation(&mut self, delivery_id: u32, stage: PresentationStage) -> Result<()> {
        let f = self.native_exports()?.report_presentation.clone().context("guest lacks visual feedback ABI")?;
        ensure!(delivery_id!=0,"visual has no delivery token");
        ensure!(f.call(&mut self.store,(self.session,delivery_id,stage as u32))?==0,"presentation rejected");
        Ok(())
    }
    pub fn send_physical_key(&mut self, usage: u16, down: bool) -> Result<()> {
        let f = self.native_exports()?.physical.clone();
        ensure!(
            f.call(
                &mut self.store,
                (self.session, u32::from(usage), u32::from(down))
            )? == 0,
            "physical key rejected"
        );
        Ok(())
    }
    pub fn type_text(&mut self, text: &str) -> Result<()> {
        let f = self.native_exports()?.text.clone();
        ensure!(text.len() <= 64 << 10, "text length limit");
        let n = text.len() as u32;
        let p = self.payload(n)?;
        self.memory
            .write(&mut self.store, p as usize, text.as_bytes())?;
        ensure!(
            f.call(&mut self.store, (self.session, p, n))? == 0,
            "direct text rejected"
        );
        Ok(())
    }
    pub fn send_clipboard_content(&mut self, c: &ClipboardContent) -> Result<()> {
        self.write_native_clipboard(c, false)
    }
    pub fn publish_clipboard_content(&mut self, c: &ClipboardContent) -> Result<()> {
        self.write_native_clipboard(c, true)
    }
    fn write_native_clipboard(&mut self, c: &ClipboardContent, publish: bool) -> Result<()> {
        let native = self.native_exports()?;
        let f = if publish {
            native.publish_clipboard.clone()
        } else {
            native.set_clipboard.clone()
        };
        ensure!(
            c.text
                .len()
                .checked_add(c.png.len())
                .is_some_and(|n| n <= MAX_CLIPBOARD),
            "clipboard length limit"
        );
        let tn = c.text.len() as u32;
        let pn = c.png.len() as u32;
        let tp = if tn == 0 { 0 } else { self.payload(tn)? };
        let pp = self.png_payload(pn)?;
        if tn > 0 {
            self.memory
                .write(&mut self.store, tp as usize, c.text.as_bytes())?;
        }
        if pn > 0 {
            self.memory.write(&mut self.store, pp as usize, &c.png)?;
        }
        ensure!(
            f.call(&mut self.store, (self.session, tp, tn, pp, pn))? == 0,
            "clipboard content rejected"
        );
        Ok(())
    }
    /// Copy both formats from one atomic guest clipboard snapshot. Retrying
    /// after a short-buffer result handles growth without partial content.
    pub fn native_clipboard(&mut self) -> Result<Option<NativeClipboard>> {
        let f = self.native_exports()?.clipboard.clone();
        let mut tc = 0u32;
        let mut pc = 0u32;
        for _ in 0..3 {
            let tp = if tc == 0 { 0 } else { self.payload(tc)? };
            let pp = self.png_payload(pc)?;
            let r = f.call(&mut self.store, (self.session, tp, tc, pp, pc, self.meta))?;
            let b = self.read_meta()?;
            let seq = u64_at(&b, 0);
            let tn = u32_at(&b, 8);
            let pn = u32_at(&b, 12);
            ensure!(
                u64::from(tn) + u64::from(pn) <= MAX_CLIPBOARD as u64,
                "clipboard snapshot length limit"
            );
            if seq == 0 {
                ensure!(r == 0, "clipboard query failed");
                return Ok(None);
            }
            if r == -2 && (tn > tc || pn > pc) {
                tc = tn;
                pc = pn;
                continue;
            }
            let n = readable(r, tc as usize + pc as usize, "native clipboard snapshot")?;
            ensure!(
                n == tn as usize + pn as usize && tn <= tc && pn <= pc,
                "clipboard snapshot inconsistent"
            );
            let text = if tn == 0 {
                String::new()
            } else {
                self.read_text(tp, tn as usize)?
            };
            let mut png = vec![0; pn as usize];
            if pn > 0 {
                self.memory.read(&self.store, pp as usize, &mut png)?;
            }
            return Ok(Some(NativeClipboard {
                sequence: seq,
                content: ClipboardContent { text, png },
            }));
        }
        Ok(None)
    }
    pub fn native_scroll_units(&mut self)->Result<u32> {
        let f=self.native_exports()?.scroll_units.clone().context("scroll ABI unavailable")?;
        Ok(f.call(&mut self.store,self.session)?)
    }
    pub fn send_native_scroll(&mut self,e:NativeScroll)->Result<()> {
        let f=self.native_exports()?.send_scroll.clone().context("scroll ABI unavailable")?;
        let r=f.call(&mut self.store,(self.session,e.x,e.y,e.unit as u32,e.dx,e.dy,e.frame_width,e.frame_height,u32::from(e.end)))?;
        ensure!(r==0,"scroll rejected");
        Ok(())
    }
    /// Typed direct input. PNG is fetched before the next input dequeue.
    /// Use this instead of legacy `next_input` for Direct Session servers.
    pub fn next_native_input(&mut self) -> Result<Option<NativeInput>> {
        self.native_exports()?;
        let Some(e) = self.next_input()? else {
            return Ok(None);
        };
        Ok(Some(match e.kind {
            8 => {
                let f=self.native_exports()?.last_scroll.clone().context("scroll ABI unavailable")?;
                let r=f.call(&mut self.store,(self.session,self.meta))?;
                ensure!(r==0,"scroll details unavailable");
                let b=self.read_meta()?;
                NativeInput::Scroll(NativeScroll{x:e.x,y:e.y,unit:NativeScrollUnit::from_id(u32_at(&b,0))?,dx:u32_at(&b,4) as i32,dy:u32_at(&b,8) as i32,end:b[12]!=0,frame_width:u32_at(&b,16),frame_height:u32_at(&b,20)})
            },
            1 => NativeInput::Keysym {
                keysym: e.keysym,
                down: e.down,
            },
            2 => NativeInput::Pointer {
                x: e.x,
                y: e.y,
                buttons: e.buttons,
            },
            4 => NativeInput::PhysicalKey {
                usage: u16::try_from(e.keysym).context("invalid HID usage")?,
                down: e.down,
            },
            5 => NativeInput::Text(e.text),
            3 => {
                let f = self.native_exports()?;
                let len = f.input_png_size.clone();
                let copy = f.input_png_copy.clone();
                let n = readable(
                    len.call(&mut self.store, self.session)?,
                    MAX_CLIPBOARD,
                    "input PNG size",
                )?;
                ensure!(
                    e.text
                        .len()
                        .checked_add(n)
                        .is_some_and(|v| v <= MAX_CLIPBOARD),
                    "clipboard input length limit"
                );
                let p = self.png_payload(n as u32)?;
                let got = readable(
                    copy.call(&mut self.store, (self.session, p, n as u32))?,
                    n,
                    "input PNG",
                )?;
                ensure!(got == n, "input PNG size changed");
                let mut png = vec![0; n];
                if n > 0 {
                    self.memory.read(&self.store, p as usize, &mut png)?;
                }
                NativeInput::Clipboard(ClipboardContent { text: e.text, png })
            }
            _ => bail!("invalid native input kind {}", e.kind),
        }))
    }
}
