//! Safe, transport-independent host for the go-desktop Go WASI preview1 reactor.
//! Own one session per instance, call it serially from your event loop. No GUI,
//! sockets, clipboard access or desktop capture are performed by this crate.
use anyhow::{Context, Result, anyhow, bail, ensure};
use wasmtime::{
    Engine, Instance, Linker, Memory, Module, Store, StoreLimits, StoreLimitsBuilder, TypedFunc,
};
use wasmtime_wasi::{
    WasiCtxBuilder,
    p1::{self, WasiP1Ctx},
};

mod native;
pub use native::{
    ClipboardContent, NativeClipboard, NativeFeatures, NativeInput, NativeScroll, NativeScrollUnit, NativeVideoPacket, NativeVisualUpdate, NativeRegion, VideoCodec, NativeVideoPacketV2, NativeVisualUpdateV2, NativeExtensionFeatures, NativeExtensionResult, NativeVisualMode, NativeLane, NativeLaneOptions, NativeLaneInfo, NativeRasterUpdate, NativePreviewUpdate, NativeRasterTile, RasterCodec, PresentationStage,
};

const MAX_PIXELS: u32 = 16 * 1024 * 1024;
const MAX_QUEUE: u32 = 16 * 1024 * 1024;
const TRANSFER: u32 = 64 * 1024;
const MAX_TEXT: usize = 1024 * 1024;
const META: u32 = 88;

/// Explicit feature flags; the host chooses whether to forward remote metadata.
#[derive(Clone, Copy, Debug, Default)]
pub struct Features {
    pub cursor: bool,
    pub clipboard: bool,
    pub continuous_updates: bool,
}
impl Features {
    fn bits(self) -> u32 {
        u32::from(self.cursor)
            | u32::from(self.clipboard) << 1
            | u32::from(self.continuous_updates) << 2
    }
}

#[derive(Clone, Copy, Debug)]
pub struct Options {
    pub queue_capacity: u32,
    pub max_pixels: u32,
    /// Enable only on an already authenticated, explicitly trusted transport.
    pub allow_trusted_none: bool,
    pub features: Features,
    /// Bound the Wasm instance's linear memory independently of frame limits.
    pub max_memory_bytes: usize,
}
impl Default for Options {
    fn default() -> Self {
        Self {
            queue_capacity: 1 << 20,
            max_pixels: 3840 * 2160,
            allow_trusted_none: false,
            features: Features::default(),
            max_memory_bytes: 384 << 20,
        }
    }
}

#[derive(Clone, Copy, Debug)]
pub enum Role {
    Client,
    Server { width: u32, height: u32 },
}
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Status {
    Connecting,
    Ready,
    Closed,
    Failed,
}
#[derive(Clone, Copy, Debug)]
pub struct QueueInfo {
    pub status: Status,
    pub input_free: u32,
    pub output_ready: u32,
    pub input_ended: bool,
    pub closed: bool,
}
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct FrameInfo {
    pub width: u32,
    pub height: u32,
    pub stride: u32,
    pub sequence: u64,
}
/// BGRA8, owned host pixels. Never stores a pointer into guest memory.
#[derive(Default)]
pub struct Frame {
    pub info: FrameInfo,
    pub bgra: Vec<u8>,
}
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct InputEvent {
    pub kind: u32,
    pub keysym: u32,
    pub down: bool,
    pub buttons: u8,
    pub x: u32,
    pub y: u32,
    pub text: String,
}
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct CursorInfo {
    pub width: u32,
    pub height: u32,
    pub stride: u32,
    pub x: i32,
    pub y: i32,
    pub hotspot_x: i32,
    pub hotspot_y: i32,
    pub visible: bool,
    pub shape_id: u64,
}
#[derive(Default)]
pub struct Cursor {
    pub info: CursorInfo,
    pub rgba: Vec<u8>,
}
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Clipboard {
    pub sequence: u64,
    pub text: String,
}

struct State {
    wasi: WasiP1Ctx,
    limits: StoreLimits,
}
struct Exports {
    free: TypedFunc<u32, ()>,
    alloc: TypedFunc<u32, u32>,
    close: TypedFunc<u32, ()>,
    step: TypedFunc<(), ()>,
    feed: TypedFunc<(u32, u32, u32), i32>,
    drain: TypedFunc<(u32, u32, u32), i32>,
    end_input: TypedFunc<u32, i32>,
    queue: TypedFunc<(u32, u32), i32>,
    last_error: TypedFunc<(u32, u32, u32), i32>,
    frame_info: TypedFunc<(u32, u32), i32>,
    frame_copy: TypedFunc<(u32, u32, u32, u32), i32>,
    publish_frame: TypedFunc<(u32, u32, u32, u32, u32), i32>,
    send_key: TypedFunc<(u32, u32, u32), i32>,
    send_pointer: TypedFunc<(u32, u32, u32, u32), i32>,
    send_text: TypedFunc<(u32, u32, u32), i32>,
    next_input: TypedFunc<(u32, u32), i32>,
    input_text: TypedFunc<(u32, u32, u32), i32>,
    cursor_info: TypedFunc<(u32, u32), i32>,
    cursor_copy: TypedFunc<(u32, u32, u32, u32), i32>,
    publish_cursor: TypedFunc<(u32, u32, u32, u32, u32, u32, u32, u32, u32, u32), i32>,
    clipboard_copy: TypedFunc<(u32, u32, u32, u32), i32>,
    publish_clipboard: TypedFunc<(u32, u32, u32), i32>,
}
impl Exports {
    fn load(i: &Instance, s: &mut Store<State>) -> Result<Self> {
        macro_rules! f {
            ($name:literal) => {
                i.get_typed_func(&mut *s, $name)?
            };
        }
        Ok(Self {
            free: f!("gd_free"),
            alloc: f!("gd_alloc"),
            close: f!("gd_close"),
            step: f!("gd_step"),
            feed: f!("gd_feed"),
            drain: f!("gd_drain"),
            end_input: f!("gd_end_input"),
            queue: f!("gd_queue_info"),
            last_error: f!("gd_last_error"),
            frame_info: f!("gd_frame_info"),
            frame_copy: f!("gd_frame_copy_snapshot"),
            publish_frame: f!("gd_publish_frame"),
            send_key: f!("gd_send_key"),
            send_pointer: f!("gd_send_pointer"),
            send_text: f!("gd_send_clipboard"),
            next_input: f!("gd_next_input"),
            input_text: f!("gd_input_text_copy"),
            cursor_info: f!("gd_cursor_info"),
            cursor_copy: f!("gd_cursor_copy_snapshot"),
            publish_cursor: f!("gd_publish_cursor"),
            clipboard_copy: f!("gd_clipboard_copy_snapshot"),
            publish_clipboard: f!("gd_publish_clipboard"),
        })
    }
}

pub struct Reactor {
    store: Store<State>,
    memory: Memory,
    f: Exports,
    native: Option<native::NativeExports>,
    native_png: u32,
    native_png_capacity: u32,
    session: u32,
    max_pixels: u32,
    transfer: u32,
    meta: u32,
    payload: u32,
    payload_capacity: u32,
}
fn readable(r: i32, cap: usize, op: &str) -> Result<usize> {
    ensure!(r >= 0, "{op} failed: ABI {r}");
    let n = r as usize;
    ensure!(n <= cap, "{op} returned an invalid size {n}");
    Ok(n)
}
fn u32_at(b: &[u8], i: usize) -> u32 {
    u32::from_le_bytes(b[i..i + 4].try_into().expect("fixed metadata"))
}
fn u64_at(b: &[u8], i: usize) -> u64 {
    u64::from_le_bytes(b[i..i + 8].try_into().expect("fixed metadata"))
}
fn frame_info(b: &[u8]) -> FrameInfo {
    FrameInfo {
        width: u32_at(b, 0),
        height: u32_at(b, 4),
        stride: u32_at(b, 8),
        sequence: u64_at(b, 16),
    }
}
fn status(s: u32) -> Result<Status> {
    Ok(match s {
        1 => Status::Connecting,
        2 => Status::Ready,
        3 => Status::Closed,
        4 => Status::Failed,
        _ => bail!("invalid ABI status: {s}"),
    })
}
fn cursor_info(b: &[u8]) -> CursorInfo {
    CursorInfo {
        width: u32_at(b, 0),
        height: u32_at(b, 4),
        stride: u32_at(b, 8),
        x: u32_at(b, 12) as i32,
        y: u32_at(b, 16) as i32,
        hotspot_x: u32_at(b, 20) as i32,
        hotspot_y: u32_at(b, 24) as i32,
        visible: b[28] != 0,
        shape_id: u64_at(b, 32),
    }
}
fn size(w: u32, h: u32, stride: u32, max: u32) -> Result<u32> {
    ensure!(
        w > 0 && h > 0 && w <= 65535 && h <= 65535,
        "invalid dimensions"
    );
    ensure!(
        w.checked_mul(h).is_some_and(|n| n <= max),
        "pixel limit exceeded"
    );
    ensure!(stride == w * 4, "unexpected non-packed RGBA/BGRA stride");
    stride
        .checked_mul(h)
        .ok_or_else(|| anyhow!("pixel size overflow"))
}
impl Reactor {
    /// Compile the trusted Go reactor once; share the returned Module across
    /// independent client/server instances. No ambient WASI filesystem or IO.
    pub fn compile(wasm: &[u8]) -> Result<Module> {
        Self::compile_with_engine(&Engine::default(), wasm)
    }
    /// Reuse the caller's Wasmtime engine and compilation policy. The host may
    /// choose low compile latency in development or its own fuel/memory policy.
    pub fn compile_with_engine(engine: &Engine, wasm: &[u8]) -> Result<Module> {
        Ok(Module::new(engine, wasm)?)
    }
    pub fn open(module: &Module, role: Role, options: Options) -> Result<Self> {
        Self::open_with_protocol(module, role, options, None, 0, 0, 0)
    }
    /// Select the direct go-desktop Session wire, not RFB. The transport must
    /// already be trusted/authenticated by the host, independently of features.
    pub fn open_native(
        module: &Module,
        role: Role,
        options: Options,
        features: NativeFeatures,
    ) -> Result<Self> {
        Self::open_with_protocol(module, role, options, Some(features), 0, 0, 0)
    }
    /// Encoded H.264 client; the renderer owns decoder and textures.
    /// The guest exposes one packet at a time, with up to two requests in flight. No CPU fallback.
    pub fn open_native_video(
        module: &Module,
        options: Options,
        features: NativeFeatures,
    ) -> Result<Self> {
        Self::open_with_protocol(module, Role::Client, options, Some(features), 1, 0, 0)
    }
    /// Ordered hybrid client; exact frames or complete H264 packets, no guest GPU.
    pub fn open_native_hybrid(module:&Module, options:Options, features:NativeFeatures)->Result<Self>{
        Self::open_with_protocol(module,Role::Client,options,Some(features),2,0,0)
    }
    /// Opt-in region visual client, with rollback to older hybrid/exact peers.
    pub fn open_native_region(module:&Module, options:Options, features:NativeFeatures)->Result<Self>{
        Self::open_with_protocol(module,Role::Client,options,Some(features),3,0,0)
    }
    /// Explicit multi-codec offer. Consumers must use next_native_video_v2.
    pub fn open_native_video_with_codecs(module:&Module, options:Options, features:NativeFeatures, codecs:&[VideoCodec])->Result<Self>{
        Self::open_with_protocol(module,Role::Client,options,Some(features),1,native::codec_mask(codecs)?,0)
    }
    pub fn open_native_hybrid_with_codecs(module:&Module, options:Options, features:NativeFeatures, codecs:&[VideoCodec])->Result<Self>{
        Self::open_with_protocol(module,Role::Client,options,Some(features),2,native::codec_mask(codecs)?,0)
    }
    pub fn open_native_region_with_codecs(module:&Module, options:Options, features:NativeFeatures, codecs:&[VideoCodec])->Result<Self>{
        Self::open_with_protocol(module,Role::Client,options,Some(features),3,native::codec_mask(codecs)?,0)
    }
    /// Open explicit file / semantic / virtual-output client extensions while
    /// leaving transport and local file lifetime under host control.
    pub fn open_native_extended(module:&Module,options:Options,features:NativeFeatures,mode:NativeVisualMode,codecs:&[VideoCodec],extensions:NativeExtensionFeatures)->Result<Self>{
        let mask=if codecs.is_empty(){0}else{native::codec_mask(codecs)?};
        let ext=extensions.bits();
        ensure!(ext!=0,"missing extension offer");
        Self::open_with_protocol(module,Role::Client,options,Some(features),mode as u8,mask,ext)
    }
    fn open_with_protocol(
        module: &Module,
        role: Role,
        options: Options,
        native_features: Option<NativeFeatures>,
        visual_mode: u8,
        codec_mask: u32,
        extension_mask:u32,
    ) -> Result<Self> {
        Self::open_with_lanes_protocol(module, role, options, native_features, visual_mode, codec_mask, extension_mask, None)
    }
    /// Open a native peer with optional independent reliable picture and
    /// expiring preview message lanes; the host still owns authentication,
    /// pairing, congestion control and all transport I/O.
    pub fn open_native_lanes(module: &Module, role: Role, options: Options, features: NativeFeatures, mode: NativeVisualMode, codecs: &[VideoCodec], extensions: NativeExtensionFeatures, lanes: NativeLaneOptions) -> Result<Self> {
        let mask = if codecs.is_empty() { 0 } else { native::codec_mask(codecs)? };
        if matches!(role, Role::Server { .. }) {
            ensure!(mask == 0 && extensions.bits() == 0, "host server codec/extension offers must be configured separately");
        }
        ensure!(lanes.picture_capacity <= MAX_QUEUE && lanes.preview_capacity <= 256 * 1024, "lane capacity exceeded");
        ensure!(lanes.preview_capacity == 0 || (lanes.allow_jpeg && lanes.preview_capacity >= 256), "preview requires JPEG and at least 256 bytes of capacity");
        Self::open_with_lanes_protocol(module, role, options, Some(features), mode as u8, mask, extensions.bits(), Some(lanes))
    }
    fn open_with_lanes_protocol(
        module: &Module,
        role: Role,
        options: Options,
        native_features: Option<NativeFeatures>,
        visual_mode: u8,
        codec_mask: u32,
        extension_mask:u32,
        lanes: Option<NativeLaneOptions>,
    ) -> Result<Self> {
        ensure!(
            (1..=MAX_PIXELS).contains(&options.max_pixels),
            "invalid pixel limit"
        );
        ensure!(
            (1..=MAX_QUEUE).contains(&options.queue_capacity),
            "invalid queue limit"
        );
        let engine = module.engine();
        let mut linker = Linker::new(engine);
        p1::add_to_linker_sync(&mut linker, |s: &mut State| &mut s.wasi)?;
        let limits = StoreLimitsBuilder::new()
            .memory_size(options.max_memory_bytes)
            .instances(1)
            .memories(1)
            .build();
        let mut store = Store::new(
            engine,
            State {
                wasi: WasiCtxBuilder::new().build_p1(),
                limits,
            },
        );
        store.limiter(|s| &mut s.limits);
        let i = linker.instantiate(&mut store, module)?;
        i.get_typed_func::<(), ()>(&mut store, "_initialize")?
            .call(&mut store, ())?;
        ensure!(
            i.get_typed_func::<(), u32>(&mut store, "gd_abi_version")?
                .call(&mut store, ())?
                == 1,
            "unsupported go-desktop WASI ABI"
        );
        let memory = i
            .get_memory(&mut store, "memory")
            .context("missing guest memory")?;
        let f = Exports::load(&i, &mut store)?;
        let allow = u32::from(options.allow_trusted_none);
        let flags = native_features.map_or_else(|| options.features.bits(), NativeFeatures::bits) | lanes.map_or(0, |l| u32::from(l.allow_jpeg) << 3);
        let native = if native_features.is_some() {
            Some(native::NativeExports::load(&i, &mut store)?)
        } else {
            None
        };
        let client_create = if visual_mode==3 {
            "gd_native_region_client_create"
        } else if visual_mode==2 {
            "gd_native_hybrid_client_create"
        } else if visual_mode==1 {
            "gd_native_video_client_create"
        } else if native.is_some() {
            "gd_native_client_create"
        } else {
            "gd_client_create_with_options"
        };
        let server_create = if native.is_some() {
            "gd_native_server_create"
        } else {
            "gd_server_create_with_options"
        };
        let session = match role {
            Role::Client if lanes.is_some() => {
                let l=lanes.unwrap();
                i.get_typed_func::<(u32,u32,u32,u32,u32,u32,u32,u32,u32,u32,u32),u32>(&mut store,"gd_native_lane_client_create")?
                    .call(&mut store,(options.queue_capacity,options.max_pixels,allow,flags,visual_mode as u32,codec_mask,extension_mask,l.picture_capacity,l.preview_capacity,0,0))?
            },
            Role::Server { width, height } if lanes.is_some() => {
                size(width,height,width.checked_mul(4).context("invalid width")?,options.max_pixels)?;
                let l=lanes.unwrap();
                i.get_typed_func::<(u32,u32,u32,u32,u32,u32,u32,u32),u32>(&mut store,"gd_native_lane_server_create")?
                    .call(&mut store,(options.queue_capacity,options.max_pixels,width,height,allow,flags,l.picture_capacity,l.preview_capacity))?
            },
            Role::Client if extension_mask!=0 => {
                i.get_typed_func::<(u32,u32,u32,u32,u32,u32,u32),u32>(&mut store,"gd_native_extended_client_create")?
                    .call(&mut store,(options.queue_capacity,options.max_pixels,allow,flags,visual_mode as u32,codec_mask,extension_mask))?
            },
            Role::Client if codec_mask!=0 => {
                let create=match visual_mode{
                    1=>"gd_native_video_client_create_with_codecs",
                    2=>"gd_native_hybrid_client_create_with_codecs",
                    3=>"gd_native_region_client_create_with_codecs",
                    _=>bail!("invalid multi-codec mode"),
                };
                let copy=if visual_mode==1{"gd_native_video_copy_v2"}else{"gd_native_visual_copy_v3"};
                i.get_typed_func::<(u32,u32,u32,u32),i32>(&mut store,copy).ok().context("guest lacks multi-codec packet ABI")?;
                i.get_typed_func::<(u32,u32,u32,u32,u32),u32>(&mut store,create)?
                    .call(&mut store,(options.queue_capacity,options.max_pixels,allow,flags,codec_mask))?
            },
            Role::Client => i
                .get_typed_func::<(u32, u32, u32, u32), u32>(&mut store, client_create)?
                .call(
                    &mut store,
                    (options.queue_capacity, options.max_pixels, allow, flags),
                )?,
            Role::Server { width, height } => {
                size(
                    width,
                    height,
                    width.checked_mul(4).context("invalid width")?,
                    options.max_pixels,
                )?;
                i.get_typed_func::<(u32, u32, u32, u32, u32, u32), u32>(&mut store, server_create)?
                    .call(
                        &mut store,
                        (
                            options.queue_capacity,
                            options.max_pixels,
                            width,
                            height,
                            allow,
                            flags,
                        ),
                    )?
            }
        };
        ensure!(session != 0, "failed to create session");
        let transfer = f.alloc.call(&mut store, TRANSFER)?;
        let meta = f.alloc.call(&mut store, META)?;
        ensure!(transfer != 0 && meta != 0, "guest allocation rejected");
        Ok(Self {
            store,
            memory,
            f,
            native,
            native_png: 0,
            native_png_capacity: 0,
            session,
            max_pixels: options.max_pixels,
            transfer,
            meta,
            payload: 0,
            payload_capacity: 0,
        })
    }
    fn read_meta(&mut self) -> Result<[u8; META as usize]> {
        let mut b = [0; META as usize];
        self.memory.read(&self.store, self.meta as usize, &mut b)?;
        Ok(b)
    }
    fn payload(&mut self, n: u32) -> Result<u32> {
        let n = n.max(1);
        if n > self.payload_capacity {
            if self.payload != 0 {
                self.f.free.call(&mut self.store, self.payload)?;
                self.payload = 0;
                self.payload_capacity = 0;
            }
            let p = self.f.alloc.call(&mut self.store, n)?;
            ensure!(p != 0, "guest payload allocation rejected");
            self.payload = p;
            self.payload_capacity = n;
        }
        Ok(self.payload)
    }
    fn read_text(&mut self, p: u32, n: usize) -> Result<String> {
        let mut bytes = vec![0; n];
        self.memory.read(&self.store, p as usize, &mut bytes)?;
        Ok(String::from_utf8(bytes)?)
    }
    pub fn step(&mut self) -> Result<()> {
        Ok(self.f.step.call(&mut self.store, ())?)
    }
    /// Returns prefix accepted. Retain the unsent suffix until a later pump.
    pub fn feed(&mut self, bytes: &[u8]) -> Result<usize> {
        let n = bytes.len().min(TRANSFER as usize);
        if n == 0 {
            return Ok(0);
        }
        self.memory
            .write(&mut self.store, self.transfer as usize, &bytes[..n])?;
        readable(
            self.f
                .feed
                .call(&mut self.store, (self.session, self.transfer, n as u32))?,
            n,
            "feed",
        )
    }
    /// Write bytes into caller-owned output. A partial transport write must be
    /// retained by the caller; bytes drained from the guest cannot be replayed.
    pub fn drain(&mut self, out: &mut [u8]) -> Result<usize> {
        let cap = out.len().min(TRANSFER as usize);
        if cap == 0 {
            return Ok(0);
        }
        let n = readable(
            self.f
                .drain
                .call(&mut self.store, (self.session, self.transfer, cap as u32))?,
            cap,
            "drain",
        )?;
        self.memory
            .read(&self.store, self.transfer as usize, &mut out[..n])?;
        Ok(n)
    }
    pub fn end_input(&mut self) -> Result<()> {
        ensure!(
            self.f.end_input.call(&mut self.store, self.session)? == 0,
            "end input failed"
        );
        Ok(())
    }
    pub fn queue(&mut self) -> Result<QueueInfo> {
        ensure!(
            self.f
                .queue
                .call(&mut self.store, (self.session, self.meta))?
                == 0,
            "queue query failed"
        );
        let b = self.read_meta()?;
        Ok(QueueInfo {
            status: status(u32_at(&b, 0))?,
            input_free: u32_at(&b, 4),
            output_ready: u32_at(&b, 8),
            input_ended: b[12] != 0,
            closed: b[13] != 0,
        })
    }
    pub fn last_error(&mut self) -> Result<String> {
        let n = readable(
            self.f
                .last_error
                .call(&mut self.store, (self.session, self.transfer, TRANSFER))?,
            TRANSFER as usize,
            "last_error",
        )?;
        self.read_text(self.transfer, n)
    }
    /// Atomically copy metadata + pixels. `false` means no fresh image yet;
    /// old `out` stays valid, including during a resize.
    pub fn read_frame(&mut self, out: &mut Frame) -> Result<bool> {
        ensure!(
            self.f
                .frame_info
                .call(&mut self.store, (self.session, self.meta))?
                == 0,
            "frame info failed"
        );
        let info = frame_info(&self.read_meta()?);
        if info.sequence == 0 || info.sequence == out.info.sequence {
            return Ok(false);
        }
        let mut cap = size(info.width, info.height, info.stride, self.max_pixels)?;
        for _ in 0..3 {
            let p = self.payload(cap)?;
            let r = self
                .f
                .frame_copy
                .call(&mut self.store, (self.session, p, cap, self.meta))?;
            let info = frame_info(&self.read_meta()?);
            if info.sequence == 0 {
                return Ok(false);
            }
            let expected = size(info.width, info.height, info.stride, self.max_pixels)?;
            if r == -2 && expected > cap {
                cap = expected;
                continue;
            }
            let n = readable(r, cap as usize, "frame snapshot")?;
            ensure!(n == expected as usize, "invalid snapshot length");
            out.bgra.resize(n, 0);
            self.memory.read(&self.store, p as usize, &mut out.bgra)?;
            out.info = info;
            return Ok(true);
        }
        Ok(false)
    }
    pub fn publish_frame(&mut self, width: u32, height: u32, bgra: &[u8]) -> Result<()> {
        let n = size(
            width,
            height,
            width.checked_mul(4).context("invalid width")?,
            self.max_pixels,
        )?;
        ensure!(bgra.len() == n as usize, "incorrect BGRA size");
        let p = self.payload(n)?;
        self.memory.write(&mut self.store, p as usize, bgra)?;
        ensure!(
            self.f
                .publish_frame
                .call(&mut self.store, (self.session, p, n, width, height))?
                == 0,
            "publish frame failed"
        );
        Ok(())
    }
    pub fn send_key(&mut self, keysym: u32, down: bool) -> Result<()> {
        ensure!(
            self.f
                .send_key
                .call(&mut self.store, (self.session, keysym, u32::from(down)))?
                == 0,
            "key event rejected"
        );
        Ok(())
    }
    pub fn send_pointer(&mut self, x: u32, y: u32, buttons: u8) -> Result<()> {
        ensure!(
            self.f
                .send_pointer
                .call(&mut self.store, (self.session, x, y, u32::from(buttons)))?
                == 0,
            "pointer event rejected"
        );
        Ok(())
    }
    pub fn send_clipboard(&mut self, text: &str) -> Result<()> {
        self.write_clipboard(text, false)
    }
    pub fn publish_clipboard(&mut self, text: &str) -> Result<()> {
        self.write_clipboard(text, true)
    }
    fn write_clipboard(&mut self, text: &str, publish: bool) -> Result<()> {
        ensure!(text.len() <= MAX_TEXT, "clipboard length limit");
        let n = text.len() as u32;
        let p = self.payload(n)?;
        self.memory
            .write(&mut self.store, p as usize, text.as_bytes())?;
        let r = if publish {
            self.f
                .publish_clipboard
                .call(&mut self.store, (self.session, p, n))?
        } else {
            self.f
                .send_text
                .call(&mut self.store, (self.session, p, n))?
        };
        ensure!(r == 0, "clipboard event rejected");
        Ok(())
    }
    pub fn clipboard(&mut self) -> Result<Option<Clipboard>> {
        let p = self.payload(MAX_TEXT as u32)?;
        let n = readable(
            self.f.clipboard_copy.call(
                &mut self.store,
                (self.session, p, MAX_TEXT as u32, self.meta),
            )?,
            MAX_TEXT,
            "clipboard snapshot",
        )?;
        let b = self.read_meta()?;
        let sequence = u64_at(&b, 0);
        if sequence == 0 {
            return Ok(None);
        }
        ensure!(
            u32_at(&b, 8) as usize == n,
            "clipboard snapshot inconsistent"
        );
        Ok(Some(Clipboard {
            sequence,
            text: self.read_text(p, n)?,
        }))
    }
    pub fn next_input(&mut self) -> Result<Option<InputEvent>> {
        let r = self
            .f
            .next_input
            .call(&mut self.store, (self.session, self.meta))?;
        if r == 0 {
            return Ok(None);
        }
        ensure!(r == 1, "input query failed");
        let b = self.read_meta()?;
        let len = u32_at(&b, 20);
        ensure!(
            len as usize
                <= if self.native.is_some() {
                    native::MAX_CLIPBOARD
                } else {
                    MAX_TEXT
                },
            "input text length limit"
        );
        let p = self.payload(len)?;
        let n = readable(
            self.f
                .input_text
                .call(&mut self.store, (self.session, p, len))?,
            len as usize,
            "input text",
        )?;
        ensure!(n == len as usize, "input text snapshot inconsistent");
        Ok(Some(InputEvent {
            kind: u32_at(&b, 0),
            keysym: u32_at(&b, 4),
            down: b[8] != 0,
            buttons: b[9],
            x: u32_at(&b, 12),
            y: u32_at(&b, 16),
            text: self.read_text(p, n)?,
        }))
    }
    pub fn read_cursor(&mut self, out: &mut Cursor) -> Result<bool> {
        let result = self
            .f
            .cursor_info
            .call(&mut self.store, (self.session, self.meta))?;
        if result == 0 {
            return Ok(false);
        }
        ensure!(result == 1, "cursor query failed");
        let info = cursor_info(&self.read_meta()?);
        let cap = if info.width == 0 || info.height == 0 {
            0
        } else {
            size(info.width, info.height, info.stride, 1024 * 1024)?
        };
        let p = self.payload(cap)?;
        let r = self
            .f
            .cursor_copy
            .call(&mut self.store, (self.session, p, cap, self.meta))?;
        if r == -2 {
            return Ok(false);
        }
        let info = cursor_info(&self.read_meta()?);
        let n = readable(r, cap as usize, "cursor snapshot")?;
        let expected = if info.width == 0 || info.height == 0 {
            0
        } else {
            size(info.width, info.height, info.stride, 1024 * 1024)?
        };
        ensure!(n == expected as usize, "invalid cursor snapshot length");
        if info == out.info {
            return Ok(false);
        }
        out.rgba.resize(n, 0);
        self.memory.read(&self.store, p as usize, &mut out.rgba)?;
        out.info = info;
        Ok(true)
    }
    pub fn publish_cursor(&mut self, c: &Cursor) -> Result<()> {
        let i = c.info;
        let n = if i.width == 0 || i.height == 0 {
            0
        } else {
            size(i.width, i.height, i.stride, 1024 * 1024)?
        };
        ensure!(
            n as usize == c.rgba.len()
                && i.x >= 0
                && i.y >= 0
                && i.hotspot_x >= 0
                && i.hotspot_y >= 0,
            "invalid cursor geometry"
        );
        let p = self.payload(n)?;
        self.memory.write(&mut self.store, p as usize, &c.rgba)?;
        ensure!(
            self.f.publish_cursor.call(
                &mut self.store,
                (
                    self.session,
                    p,
                    n,
                    i.width,
                    i.height,
                    i.x as u32,
                    i.y as u32,
                    i.hotspot_x as u32,
                    i.hotspot_y as u32,
                    u32::from(i.visible)
                )
            )? == 0,
            "publish cursor rejected"
        );
        Ok(())
    }
}
impl Drop for Reactor {
    fn drop(&mut self) {
        let _ = self.f.close.call(&mut self.store, self.session);
        for p in [self.transfer, self.meta, self.payload, self.native_png] {
            if p != 0 {
                let _ = self.f.free.call(&mut self.store, p);
            }
        }
    }
}
