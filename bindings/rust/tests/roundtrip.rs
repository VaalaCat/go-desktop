use anyhow::{Result, ensure};
use std::{
    env, fs,
    time::{Duration, Instant},
};
use go_desktop_wasi::{
    Clipboard, ClipboardContent, Cursor, CursorInfo, Features, Frame, NativeFeatures, NativeInput, NativeScroll, NativeScrollUnit,
    Options, Reactor, Role, Status,
};

struct Link {
    bytes: [u8; 37],
    at: usize,
    end: usize,
}
impl Default for Link {
    fn default() -> Self {
        Self {
            bytes: [0; 37],
            at: 0,
            end: 0,
        }
    }
}
impl Link {
    fn pump(&mut self, from: &mut Reactor, to: &mut Reactor) -> Result<()> {
        if self.at == self.end {
            self.at = 0;
            self.end = from.drain(&mut self.bytes)?;
        }
        if self.at < self.end {
            self.at += to.feed(&self.bytes[self.at..self.end])?;
        }
        Ok(())
    }
}
struct Pair {
    server: Reactor,
    client: Reactor,
    ab: Link,
    ba: Link,
}
impl Pair {
    fn pump(&mut self) -> Result<()> {
        self.ab.pump(&mut self.server, &mut self.client)?;
        self.ba.pump(&mut self.client, &mut self.server)?;
        self.server.step()?;
        self.client.step()?;
        Ok(())
    }
    fn until(&mut self, mut cond: impl FnMut(&mut Self) -> Result<bool>) -> Result<()> {
        let now = Instant::now();
        while !cond(self)? {
            self.pump()?;
            for r in [&mut self.server, &mut self.client] {
                if r.queue()?.status == Status::Failed {
                    anyhow::bail!("session failed: {}", r.last_error()?);
                }
            }
            ensure!(
                now.elapsed() < Duration::from_secs(15),
                "session roundtrip timed out"
            );
        }
        Ok(())
    }
}
#[test]
fn real_go_wasi_roundtrip() -> Result<()> {
    // The test deliberately requires the actual Go reactor, never a mock ABI.
    let path = env::var("GO_DESKTOP_WASI_PATH")
        .expect("set GO_DESKTOP_WASI_PATH to the built Go WASI reactor");
    eprintln!("compiling actual Go reactor");
    let mut cfg = wasmtime::Config::new();
    cfg.cranelift_opt_level(wasmtime::OptLevel::None);
    let engine = wasmtime::Engine::new(&cfg)?;
    let module = Reactor::compile_with_engine(&engine, &fs::read(path)?)?;
    eprintln!("opening independent reactor instances");
    let opt = Options {
        queue_capacity: 83,
        max_pixels: 100_000,
        allow_trusted_none: true,
        features: Features {
            cursor: true,
            clipboard: true,
            continuous_updates: true,
        },
        ..Default::default()
    };
    let mut p = Pair {
        server: Reactor::open(
            &module,
            Role::Server {
                width: 79,
                height: 52,
            },
            opt,
        )?,
        client: Reactor::open(
            &module,
            Role::Client,
            Options {
                queue_capacity: 101,
                ..opt
            },
        )?,
        ab: Link::default(),
        ba: Link::default(),
    };
    eprintln!("pumping actual fragmented transport");
    let mut pixels = vec![0; 79 * 52 * 4];
    for (i, px) in pixels.chunks_exact_mut(4).enumerate() {
        px.copy_from_slice(&[(i % 127) as u8, (i % 73) as u8, (i % 53) as u8, 255]);
    }
    p.server.publish_frame(79, 52, &pixels)?;
    let mut frame = Frame::default();
    p.until(|p| Ok(p.client.read_frame(&mut frame)? && frame.bgra == pixels))?;
    assert_eq!((frame.info.width, frame.info.height), (79, 52));
    p.client.send_key(97, true)?;
    p.client.send_key(97, false)?;
    for down in [true, false] {
        p.until(|p| {
            if let Some(e) = p.server.next_input()? {
                assert_eq!((e.kind, e.keysym, e.down), (1, 97, down));
                Ok(true)
            } else {
                Ok(false)
            }
        })?;
    }
    p.client.send_pointer(17, 23, 1)?;
    p.until(|p| {
        if let Some(e) = p.server.next_input()? {
            assert_eq!((e.kind, e.x, e.y, e.buttons), (2, 17, 23, 1));
            Ok(true)
        } else {
            Ok(false)
        }
    })?;
    p.client.send_clipboard("go-desktop 中文")?;
    p.until(|p| {
        if let Some(e) = p.server.next_input()? {
            assert_eq!((e.kind, e.text.as_str()), (3, "go-desktop 中文"));
            Ok(true)
        } else {
            Ok(false)
        }
    })?;
    let mut cursor = Cursor::default();
    p.server.publish_cursor(&Cursor {
        info: CursorInfo {
            width: 2,
            height: 2,
            stride: 8,
            x: 17,
            y: 23,
            hotspot_x: 1,
            hotspot_y: 1,
            visible: true,
            shape_id: 0,
        },
        rgba: vec![
            255, 0, 0, 255, 0, 255, 0, 255, 0, 0, 255, 255, 255, 255, 255, 0,
        ],
    })?;
    p.until(|p| {
        p.client.read_cursor(&mut cursor)?;
        Ok(cursor.info.visible && cursor.info.x == 17 && cursor.info.width == 2)
    })?;
    assert_eq!(cursor.rgba.len(), 16);
    assert_eq!((cursor.info.hotspot_x, cursor.rgba[15]), (1, 0));
    p.server.publish_clipboard("remote 中文")?;
    p.until(|p| {
        Ok(matches!(p.client.clipboard()?,Some(Clipboard{text,..}) if text=="remote 中文"))
    })?;
    let old = frame.info.sequence;
    pixels.truncate(65 * 52 * 4);
    pixels[0] ^= 255;
    p.server.publish_frame(65, 52, &pixels)?;
    p.until(|p| {
        p.client.read_frame(&mut frame)?;
        Ok(frame.info.width == 65 && frame.info.sequence > old && frame.bgra == pixels)
    })?;
    assert!(p.server.publish_frame(1, 1, &[]).is_err());
    println!(
        "PASS actual Rust Wasmtime host with two Go WASI reactors, 37-byte backpressure transport, pixel-exact frames/resize, key, pointer, UTF-8 clipboard and cursor."
    );
    drop(p);
    direct_roundtrip(&module)?;
    Ok(())
}

fn direct_roundtrip(module: &wasmtime::Module) -> Result<()> {
    eprintln!("opening explicit direct Session reactor instances");
    let opt = Options {
        queue_capacity: 83,
        max_pixels: 100_000,
        allow_trusted_none: true,
        ..Default::default()
    };
    let features = NativeFeatures {
        cursor: true,
        clipboard: true,
        input: true,
        scroll_units:3,
    };
    let mut p = Pair {
        server: Reactor::open_native(
            module,
            Role::Server {
                width: 79,
                height: 52,
            },
            opt,
            features,
        )?,
        client: Reactor::open_native(
            module,
            Role::Client,
            Options {
                queue_capacity: 101,
                ..opt
            },
            features,
        )?,
        ab: Link::default(),
        ba: Link::default(),
    };
    assert!(p.client.is_native() && p.server.is_native());
    let mut pixels = vec![0; 79 * 52 * 4];
    for (i, px) in pixels.chunks_exact_mut(4).enumerate() {
        px.copy_from_slice(&[i as u8, (i >> 8) as u8, (i >> 4) as u8, 255]);
    }
    p.server.publish_frame(79, 52, &pixels)?;
    let mut frame = Frame::default();
    p.until(|p| Ok(p.client.read_frame(&mut frame)? && frame.bgra == pixels))?;
    p.client.send_physical_key(4, true)?;
    p.until(|p| {
        Ok(matches!(
            p.server.next_native_input()?,
            Some(NativeInput::PhysicalKey {
                usage: 4,
                down: true
            })
        ))
    })?;
    assert_eq!(p.client.native_scroll_units()?,3);
    let scroll=NativeScroll{x:12,y:14,unit:NativeScrollUnit::Pixels,dx:3,dy:-7,frame_width:79,frame_height:52,end:false};
    p.client.send_native_scroll(scroll)?;
    p.until(|p|Ok(matches!(p.server.next_native_input()?,Some(NativeInput::Scroll(v)) if v==scroll)))?;
    p.client.type_text("直接输入😀")?;
    p.until(|p| {
        Ok(matches!(p.server.next_native_input()?,Some(NativeInput::Text(v)) if v=="直接输入😀"))
    })?;
    let content = ClipboardContent {
        text: "go-desktop 中文".into(),
        png: vec![
            137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 13, 73, 72, 68, 82, 0, 0, 0, 1, 0, 0, 0, 1,
            8, 6, 0, 0, 0, 31, 21, 196, 137, 0, 0, 0, 13, 73, 68, 65, 84, 120, 156, 99, 248, 207,
            208, 240, 31, 0, 6, 0, 2, 127, 33, 2, 115, 59, 0, 0, 0, 0, 73, 69, 78, 68, 174, 66, 96,
            130,
        ],
    };
    p.client.send_clipboard_content(&content)?;
    p.until(|p| {
        Ok(matches!(p.server.next_native_input()?,Some(NativeInput::Clipboard(v)) if v==content))
    })?;
    p.server.publish_clipboard_content(&content)?;
    p.until(|p| Ok(matches!(p.client.native_clipboard()?,Some(v) if v.content==content)))?;
    p.server.publish_cursor(&Cursor {
        info: CursorInfo {
            width: 1,
            height: 1,
            stride: 4,
            x: 17,
            y: 23,
            visible: true,
            ..Default::default()
        },
        rgba: vec![123, 34, 56, 255],
    })?;
    let mut cursor = Cursor::default();
    p.until(|p| {
        p.client.read_cursor(&mut cursor)?;
        Ok(cursor.info.visible && cursor.info.x == 17 && cursor.rgba == [123, 34, 56, 255])
    })?;
    assert!(!p.client.read_frame(&mut frame)?); // metadata not framebuffer
    let old = frame.info.sequence;
    pixels[0] ^= 255;
    p.server.publish_frame(79, 52, &pixels)?;
    p.until(|p| {
        p.client.read_frame(&mut frame)?;
        Ok(frame.info.sequence > old && frame.bgra == pixels)
    })?;
    let old = frame.info.sequence;
    pixels.truncate(65 * 52 * 4);
    p.server.publish_frame(65, 52, &pixels)?;
    p.until(|p| {
        p.client.read_frame(&mut frame)?;
        Ok(frame.info.sequence > old && frame.info.width == 65 && frame.bgra == pixels)
    })?;
    assert!(
        p.client
            .send_clipboard_content(&ClipboardContent {
                text: "x".repeat((8 << 20) + 1),
                png: vec![]
            })
            .is_err()
    );
    println!(
        "PASS actual Rust Wasmtime direct Session with two Go WASI reactors, 37-byte fragments, exact full/delta/resize, physical HID, direct unicode, bidirectional UTF-8+PNG clipboard, independent cursor."
    );
    Ok(())
}
