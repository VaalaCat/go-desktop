/* RFB and Native Session renderer. Runs as either a classic or module worker. */
(() => {
  const laneIDs = { control: 0, picture: 1, preview: 2 };
  const configs = {
    h264: { codec: "avc1.640028", optimizeForLatency: true },
    h265: { codec: "hev1.1.6.L120.B0", optimizeForLatency: true },
    av1: { codec: "av01.0.08M.08", optimizeForLatency: true },
    vp8: { codec: "vp8", optimizeForLatency: true },
    vp9: { codec: "vp09.00.10.08", optimizeForLatency: true },
  };
  const has = (mask, bit) => Math.floor(mask / 2 ** bit) % 2 === 1;
  const message = error => error?.message ?? String(error);
  const errorInfo = (error, code = "failed", fallback = "Desktop operation failed") => ({
    code: typeof error?.code === "string" && error.code.trim() ? error.code : error?.name === "AbortError" ? "aborted" : code, message: error?.message ?? (typeof error === "string" ? error : fallback),
  });
  class VideoError extends Error {
    constructor(error) { super(message(error)); this.code = errorInfo(error, "video-decode-failed").code; }
  }
  let session, sdk, viewerModule, supportedCodecs, canvas, context, previewCanvas, previewContext;
  const emit = (run, event, transfer) => {
    if (session === run) postMessage({ ...event, generation: run.generation }, transfer ?? []);
  };
  const geometryMethods = new Set(["switchDisplay", "setDisplayMode", "resizeDesktop"]);

  function loadSDK(options) {
    if (!sdk) {
      if (self.GoDesktop?.abiVersion === 1) sdk = Promise.resolve(self.GoDesktop);
      else {
        viewerModule ??= import("./desktop-viewer.js");
        sdk = viewerModule.then(module => module.loadGoDesktop(options));
      }
    }
    return sdk;
  }

  const sdkVersions = api => ({ abiVersion: api.abiVersion, sessionVersion: api.sessionVersion?.() });

  // 新会话替换旧句柄；SDK 和画布留在同一个 Worker 中。
  async function open(generation, options) {
    close();
    const run = session = {
      generation, native: options.protocol === "native", lanes: options.lanes,
      pending: { control: [], picture: [] }, preview: [], queued: 0, ended: new Set(), ending: new Set(),
      maxPixels: options.maxPixels, maxQueuedBytes: options.maxQueuedBytes, videoDecodeTimeoutMs: options.videoDecodeTimeoutMs,
      inputs: [], contacts: new Map(), out: new Uint8Array(65536), visual: null, frame: 0,
      sequence: "", sentBytes: 0, receivedBytes: 0, forwardTouchPressure: options.forwardTouchPressure, codecTimestamp: 0, previewDecodes: new Set(), previewPending: [], previewPendingBytes: 0, previewActive: 0,
    };
    try {
      const api = await loadSDK(options).catch(error => {
        emit(run, { kind: "worker-init-error", error: errorInfo(error) });
        throw error;
      });
      if (session !== run) return;
      if (options.socketOptions) viewerModule ??= import("./desktop-viewer.js");
      if (run.native) supportedCodecs ??= Promise.all(Object.entries(configs).map(async ([codec, config]) => {
        try { return (await self.VideoDecoder?.isConfigSupported(config))?.supported ? codec : null; }
        catch { return null; }
      })).then(codecs => codecs.filter(Boolean));
      const [supported, transportModule] = await Promise.all([run.native ? supportedCodecs : [], options.socketOptions && viewerModule]);
      if (session !== run) return;
      run.api = api;
      if (run.native) {
        const selected = options.codecs === "none" ? [] : options.codecs === "auto" ? supported : supported.filter(codec => options.codecs.includes(codec));
        run.codecs = selected;
        run.handle = api.createNativeLaneClient(options.capacity, options.maxPixels, true,
          Number(options.cursor) | (options.clipboard ? 2 : 0) | (options.enableInput ? 4 : 0) | 8 | 16 | 32 | (selected.length ? 256 : 0),
          3, selected, options.extensions ?? 31, options.timeoutMs,
          run.lanes.includes("picture") ? options.pictureCapacity : 0, run.lanes.includes("preview") ? 8192 : 0, 8, 256 * 1024,
          ...(options.initialColorDepth ? [options.initialColorDepth] : []));
        emit(run, { kind: "codecs", codecs: supported });
      } else {
        const { cursor, clipboard, continuousUpdates, jpegQuality, capacity, maxPixels, password } = options;
        const flags = (cursor ? 1 : 0) | (clipboard ? 2 : 0) | (continuousUpdates ? 4 : 0);
        const settings = jpegQuality ? { cursor, clipboard, continuousUpdates, jpegQuality } : flags;
        run.handle = password ? api.createClientWithPassword(capacity, maxPixels, password, settings)
          : api.createClientWithOptions(capacity, maxPixels, true, settings);
      }
      if (!run.handle) throw errorInfo("Could not open the desktop WASM session", "wasm-session-failed");
      if (transportModule) {
        const transport = run.transport = new transportModule.WebSocketTransport(options.socketOptions);
        transport.onOpen(() => schedule(run));
        transport.onData((lane, data) => { run.receivedBytes += data.length; enqueueBytes(run, lane, data); schedule(run); });
        transport.onClose((reason, lane) => { if (session === run) endLanes(run, reason, lane); });
      }
      api.onChange(run.handle, () => schedule(run));
      schedule(run);
    } catch (error) { fail(run, error); }
  }

  function schedule(run) {
    if (session !== run || !run.handle || run.scheduled) return;
    run.scheduled = true;
    queueMicrotask(() => {
      run.scheduled = false;
      if (session === run) pump(run);
    });
  }

  // 单独执行可靠 lane 流控、输入队列、元数据和画面解码。
  function pump(run) {
    const { api, handle } = run;
    try {
      let more = false, congested = false;
      // 1. 按 lane 交付输入，保留可靠路上未接受的尾部。
      for (const lane of run.lanes) {
        if (run.ended.has(lane)) continue;
        const id = laneIDs[lane];
        if (lane === "preview") {
          for (const data of run.preview.splice(0)) api.feedNativeLane(handle, id, data);
          if (run.ending.has(lane)) closePreview(run);
          continue;
        } else {
          const queue = run.pending[lane];
          let fed = 0;
          for (; fed < 32 && queue.length; fed++) {
            const data = queue[0], accepted = run.native ? api.feedNativeLane(handle, id, data) : api.feed(handle, data);
            if (accepted < 0 || accepted > data.length) throw errorInfo(api.status(handle)?.error, "session-closed", "Desktop input stream closed");
            run.queued -= accepted;
            if (accepted === data.length) queue.shift();
            else if (accepted) queue[0] = data.subarray(accepted);
            else break;
          }
          more ||= fed === 32 && queue.length > 0;
        }
        if (run.ending.has(lane) && !run.pending[lane].length) {
          if (run.native) api.endNativeLane(handle, id);
          else api.endInput(handle);
          run.ending.delete(lane);
          run.ended.add(lane);
        }
      }
      if (run.transportClosed && !run.ending.size && (run.capabilities !== undefined || run.closeReason)) {
        emit(run, { kind: "ended", reason: run.closeReason });
        close();
        return;
      }
      // 2. 握手完成后读取元数据、处理输入并解码下一帧。
      const state = api.status(handle);
      if (!state || state.status >= 3) throw errorInfo(state?.error, "session-closed", "Desktop stream closed");
      if (state.status === 2 && !run.transportClosed) {
        if (run.capabilities === undefined) {
          run.capabilities = run.native ? api.desktopCapabilities(handle) : 0;
          if (run.lanes.includes("preview") && !has(run.capabilities, 46)) closePreview(run);
          emit(run, { kind: "ready", capabilities: run.capabilities, extensionFeatures: run.native ? api.nativeExtensionFeatures?.(handle) ?? 0 : 0,
            ...sdkVersions(api) });
        }
        if (run.native) {
          readExtension(run);
          for (let error; (error = api.takeOperationError(handle)) != null;) {
            if (error.code === "digitizer-stale") invalidateGeometry(run);
            emit(run, { kind: "operationerror", error: errorInfo(error) });
          }
          prefetchGeometry(run);
        }
        more = pumpInputs(run) || more;
        readMetadata(run);
        if (!run.visual && !run.awaitingFrame) {
          if (!run.native) drawRFB(run);
          else {
            const visual = api.nextVisual(handle);
            if (visual) {
              if (!run.firstVisual && !visual.isPreviewOnly) {
                run.firstVisual = true;
                if (visual.receiveAgeMs !== undefined) emit(run, { kind: "first-visual", receivedAt: performance.timeOrigin + performance.now() - visual.receiveAgeMs });
              }
              run.visual = visual;
              void draw(run, visual).catch(error => fail(run, error)).finally(() => {
                run.visual = null;
                if (session === run && (context || visual.isPreviewOnly || visual.unchanged)) schedule(run);
              });
            }
          }
        }
      }
      // 3. 把各 lane 的响应发回传输。
      for (const lane of run.lanes) {
        if (run.transportClosed || run.ended.has(lane)) continue;
        if (lane === "preview" && api.nativeLaneState(handle, laneIDs.preview)?.closed) {
          closePreview(run);
          continue;
        }
        let drained = 0;
        for (; drained < 16; drained++) {
          const available = run.transport?.availableSendBytes(lane) ?? run.out.length;
          if (!available || (lane === "preview" && available < 8192)) {
            if (run.transport?.isOpen(lane)) {
              const pending = run.native ? api.nativeLaneState(handle, laneIDs[lane])?.outputReady : api.status(handle)?.outputReady;
              congested ||= pending > 0;
            }
            break;
          }
          const out = available < run.out.length ? run.out.subarray(0, available) : run.out;
          const count = run.native ? api.drainNativeLane(handle, laneIDs[lane], out) : api.drain(handle, out);
          if (count < 0) {
            if (lane === "preview" && count === -1) { closePreview(run); break; }
            throw errorInfo("Desktop output stream closed", "session-closed");
          }
          if (!count) break;
          if (run.transport) {
            run.transport.send(lane, run.out.subarray(0, count));
            run.sentBytes += count;
          } else {
            const data = run.out.slice(0, count);
            emit(run, { kind: "bytes", lane, data }, [data.buffer]);
          }
        }
        if (drained === 16) more = true;
      }
      if (congested) run.congestionTimer ??= setTimeout(() => { run.congestionTimer = undefined; schedule(run); }, 16);
      else { clearTimeout(run.congestionTimer); run.congestionTimer = undefined; }
      if (run.transport && (run.reportedReceived !== run.receivedBytes || run.reportedSent !== run.sentBytes)) {
        run.reportedReceived = run.receivedBytes;
        run.reportedSent = run.sentBytes;
        emit(run, { kind: "traffic", sentBytes: run.sentBytes, receivedBytes: run.receivedBytes });
      }
      if (more) schedule(run);
    } catch (error) { fail(run, error); }
  }

  // 等坐标 RPC 时只暂缓浏览器触点，不阻塞其他设备的输入。
  function pumpInputs(run) {
    const { api, handle } = run;
    let consumed = 0;
    for (; consumed < 128 && run.inputs.length && !run.inputPending; consumed++) {
      const index = run.inputs.findIndex(entry => !isBrowserContact(entry) || run.touchGeometry || !run.geometryQuery);
      if (index < 0) break;
      const entry = run.inputs[index];
      let result;
      try {
        if (entry.extension) result = beginExtension(run, entry);
        else if (entry.digitizer) result = sendDigitizer(run, entry.digitizer);
        else if (entry.method === "nativeDigitizer") {
          if (!run.sequence) throw errorInfo("Wait for the first displayed frame", "not-ready");
          const query = run.touchGeometry ?? prefetchGeometry(run, true);
          Promise.resolve(query).then(value => settleInput(run, entry, value), error => settleInput(run, entry, undefined, errorInfo(error)));
          run.inputs.splice(index, 1);
          continue;
        } else {
          if (geometryMethods.has(entry.method)) {
            run.geometryChanging = true;
            invalidateGeometry(run, false);
            // 使用旧触点保存的令牌释放，不在几何变更后再发送。
            const released = sendDigitizer(run, { phase: "cancel" });
            if (released === -3) break;
          }
          result = api[entry.method](handle, ...entry.args);
        }
      } catch (error) { result = Promise.reject(error); }
      if (result === -3) break;
      run.inputs.splice(run.inputs.indexOf(entry), 1);
      if (entry.extension?.wait && result === 0) continue;
      if (result?.then) {
        run.inputPending = true;
        Promise.resolve(result).then(value => settleInput(run, entry, value), error => settleInput(run, entry, undefined, errorInfo(error))).finally(() => {
          if (geometryMethods.has(entry.method)) run.geometryChanging = false;
          run.inputPending = false;
          schedule(run);
        });
      } else {
        if (geometryMethods.has(entry.method)) run.geometryChanging = false;
        settleInput(run, entry, result, result < 0 ? errorInfo("Desktop input was rejected", "input-rejected") : undefined);
      }
    }
    return consumed === 128 && run.inputs.length > 0 && !run.inputPending;
  }

  function settleInput(run, entry, value, error) {
    if (entry.request !== undefined) emit(run, { kind: "result", request: entry.request, value, error });
    else if (error) emit(run, { kind: "operationerror", error: errorInfo(error) });
  }

  const isBrowserContact = ({ digitizer: d }) => d && !d.frame && !d.pen && d.phase !== "cancel";

  // 每次画面几何变化发起一次查询；词典中的触点抬起不影响几何缓存。
  function invalidateGeometry(run, cancel = true) {
    run.touchGeometry = undefined;
    run.geometryAttempt = undefined;
    run.inputs = run.inputs.filter(entry => !isBrowserContact(entry));
    if (cancel && (run.contacts.size || run.pen) && run.inputs[0]?.digitizer?.phase !== "cancel")
      run.inputs.unshift({ digitizer: { phase: "cancel" } });
  }

  function prefetchGeometry(run, requested = false) {
    if (run.geometryChanging || !run.sequence || !(has(run.capabilities, 48) || has(run.capabilities, 49))) {
      if (requested) throw errorInfo("Digitizer geometry is unavailable", "unsupported");
      return;
    }
    if (run.touchGeometry) return run.touchGeometry;
    if (run.geometryQuery) {
      if (run.geometryQuery.attempt === run.geometryAttempt) return run.geometryQuery.result;
      return requested ? run.geometryQuery.result.catch(() => {}).then(() => prefetchGeometry(run, true)) : undefined;
    }
    if (run.geometryAttempt?.sequence === run.sequence) {
      if (requested) throw run.geometryAttempt.error ?? errorInfo("Digitizer geometry is unavailable", "unsupported");
      return;
    }
    const attempt = run.geometryAttempt = { sequence: run.sequence };
    const result = Promise.resolve().then(() => {
      if (session !== run) throw errorInfo("Desktop session closed", "closed");
      return run.api.nativeDigitizer(run.handle, attempt.sequence);
    }).then(info => {
      if (run.geometryAttempt !== attempt) throw errorInfo("Digitizer geometry changed", "digitizer-stale");
      run.touchGeometry = info;
      return info;
    }).catch(error => {
      if (run.geometryAttempt === attempt) {
        attempt.error = error;
        run.inputs = run.inputs.filter(entry => !isBrowserContact(entry));
        if (error?.code !== "digitizer-stale") emit(run, { kind: "operationerror", error: errorInfo(error) });
      }
      throw error;
    }).finally(() => { run.geometryQuery = undefined; if (session === run) schedule(run); });
    run.geometryQuery = { attempt, result };
    void result.catch(() => {});
    return result;
  }

  function displayed(run, { sequence, width, height, deliveryID }) {
    // Canvas calls report a submitted draw, not monitor scanout.
    if (deliveryID) run.api.reportNativePresentation?.(run.handle, deliveryID, 2);
    if (run.displayedWidth !== width || run.displayedHeight !== height) {
      invalidateGeometry(run);
      run.displayedWidth = width;
      run.displayedHeight = height;
    }
    run.sequence = sequence;
    prefetchGeometry(run);
  }

  // 启动唯一在途的扩展操作；一个结果对应一个请求。
  function beginExtension(run, entry) {
    // 1. WASM 同时只处理一个扩展操作。
    if (run.extension) return -3;
    const { request, data } = entry.extension;
    const result = run.api.beginNativeExtension(run.handle, JSON.stringify(request), data);
    if (result === 0) run.extension = entry;
    return result;
  }

  function readExtension(run) {
    if (!run.extension) return;
    const raw = run.api.takeNativeExtension(run.handle);
    if (!raw) return;
    const entry = run.extension;
    run.extension = undefined;
    const metadata = JSON.parse(raw.metadata);
    const result = { metadata, data: raw.data };
    const error = metadata.ok === false ? errorInfo(metadata.error, metadata.error_code) : undefined;
    emit(run, { kind: "extension", operation: entry.extension.request.operation,
      request: entry.extension.wait ? entry.request : undefined, result, error }, [result.data.buffer]);
  }

  // 用最后已绘制的帧查询坐标，按原始设备阶段发送触点或手写笔。
  function sendDigitizer(run, input) {
    const { api, handle } = run;
    // 1. 用原坐标和几何令牌释放已送出的触点。
    if (input.phase === "cancel") {
      if (run.contacts.size) {
        for (const [geometry, contacts] of groupContacts(run.contacts.values())) {
          const result = api.sendTouchFrame(handle, JSON.stringify({ Geometry: JSON.parse(geometry), Contacts: contacts.map(({ event }) => ({ ...event, Phase: 4 })) }));
          if (result === -3) return result;
          for (const { event } of contacts) run.contacts.delete(event.ID);
        }
      }
      if (run.pen) {
        const result = api.sendPenEvent(handle, JSON.stringify({ ...run.pen, Phase: run.pen.Phase === 5 ? 6 : 4, Pressure: 0 }));
        if (result === -3) return result;
        run.pen = null;
      }
      return 0;
    }
    if (input.frame) {
      const result = api.sendTouchFrame(handle, JSON.stringify(input.frame));
      if (result === 0) trackTouches(run, input.frame);
      return result;
    }
    if (input.pen) {
      const result = api.sendPenEvent(handle, JSON.stringify(input.pen));
      if (result === 0) trackPen(run, input.pen);
      return result;
    }
    // 2. 为浏览器坐标取得几何；结束阶段沿用该触点之前的位置。
    const pen = input.kind === "pen";
    if (!has(run.capabilities, pen ? 49 : 48)) return -2;
    const prior = pen ? run.pen : run.contacts.get(input.id)?.event;
    if (input.phase !== 1 && input.phase !== 5 && !prior) return 0;
    if (!run.touchGeometry) return 0;
    const { Geometry, Capabilities } = run.touchGeometry;
    if (!pen && input.phase === 1 && (prior || run.contacts.size >= Capabilities.MaxTouches)) return 0;
    if (pen && (!Capabilities.Pen || (input.phase === 5 && !Capabilities.PenHover))) return 0;
    const terminal = [3, 4, 6].includes(input.phase);
    const position = terminal && prior ? prior.Position : {
      X: Math.min(Geometry.Size.X - 1, Math.max(0, Math.floor((input.x + 0.5) * Geometry.Size.X / input.width))),
      Y: Math.min(Geometry.Size.Y - 1, Math.max(0, Math.floor((input.y + 0.5) * Geometry.Size.Y / input.height))),
    };
    const event = { ID: input.id, Phase: input.phase, Position: position };
    if ((pen ? Capabilities.PenPressure : run.forwardTouchPressure && Capabilities.TouchPressure) && Number.isFinite(input.pressure)) {
      event.HasPressure = true;
      event.Pressure = terminal ? 0 : Math.round(Math.min(1, Math.max(0, input.pressure)) * 65535);
    }
    if (pen) {
      if (Capabilities.PenTilt && Number.isFinite(input.tiltX) && Number.isFinite(input.tiltY)) {
        event.HasTilt = true;
        event.TiltX = Math.round(input.tiltX);
        event.TiltY = Math.round(input.tiltY);
      }
      Object.assign(event, { Geometry, Eraser: input.eraser, Barrel: input.barrel });
      const result = api.sendPenEvent(handle, JSON.stringify(event));
      if (result === 0) trackPen(run, event, Capabilities.PenHover);
      return result;
    }
    const frame = { Geometry, Contacts: [event] };
    const result = api.sendTouchFrame(handle, JSON.stringify(frame));
    if (result === 0) trackTouches(run, frame);
    return result;
  }

  function groupContacts(contacts) {
    const groups = new Map();
    for (const contact of contacts) {
      const key = JSON.stringify(contact.geometry);
      if (!groups.has(key)) groups.set(key, []);
      groups.get(key).push(contact);
    }
    return groups;
  }

  function trackTouches(run, frame) {
    for (const event of frame.Contacts) {
      if (event.Phase < 3) run.contacts.set(event.ID, { geometry: frame.Geometry, event });
      else run.contacts.delete(event.ID);
    }
  }
  function trackPen(run, event, hover = run.touchGeometry?.Capabilities.PenHover) {
    run.pen = event.Phase === 4 || event.Phase === 6 || (event.Phase === 3 && !hover) ? null
      : event.Phase === 3 ? { ...event, Phase: 5 } : event;
  }

  function readMetadata(run) {
    const { api, handle } = run;
    const clip = (run.native ? api.nativeClipboardSnapshot ?? api.clipboardSnapshot : api.clipboardSnapshot)(handle);
    if (clip && clip.sequence !== run.clipboardSequence) {
      run.clipboardSequence = clip.sequence;
      const png = clip.png?.length ? clip.png : null;
      emit(run, { kind: "clipboard", ...clip, png }, png ? [png.buffer] : []);
    }
    let cursor = api.cursorInfo(handle);
    if (!cursor) return;
    const prev = run.cursor;
    const shapeChanged = !prev || prev.shapeId !== cursor.shapeId || prev.visible !== cursor.visible;
    if (!shapeChanged && prev.x === cursor.x && prev.y === cursor.y) return;
    let pixels;
    if (shapeChanged && cursor.visible && cursor.width && cursor.height) {
      pixels = new Uint8Array(cursor.width * cursor.height * 4);
      cursor = api.copyCursorSnapshot(handle, pixels);
      if (!cursor || cursor.bytes !== pixels.length) return;
    }
    run.cursor = cursor;
    emit(run, { kind: "cursor", cursor, pixels, shapeChanged }, pixels ? [pixels.buffer] : []);
  }

  function resizeCanvas(width, height, full) {
    if (canvas.width !== width) canvas.width = width;
    if (canvas.height !== height) canvas.height = height;
    if (full) context.clearRect(0, 0, width, height);
  }

  function paintFrame(width, height, full, tiles) {
    resizeCanvas(width, height, full);
    for (const tile of tiles) {
      if (tile.image) context.drawImage(tile.image, tile.x, tile.y, tile.width, tile.height);
      else {
        const pixels = new Uint8ClampedArray(tile.pixels.buffer, tile.pixels.byteOffset, tile.pixels.byteLength);
        context.putImageData(new ImageData(pixels, tile.width, tile.height), tile.x, tile.y);
      }
    }
  }

  // 读取 RFB 增量；ABI 像素为 BGRA，在 Worker 内转成 RGBA。
  function drawRFB(run) {
    const { api, handle } = run;
    const info = api.frameInfo(handle);
    if (!info?.sequence || info.sequence === run.rfbSequence) return;
    const { width, height } = info;
    const packed = width * height * 4, size = info.stride * height;
    if (width < 1 || height < 1 || width * height > run.maxPixels || info.stride < width * 4 || size > 64 << 20)
      throw errorInfo("Invalid RFB framebuffer layout", "invalid-frame");
    if (run.pixels?.length !== size) run.pixels = new Uint8Array(size);
    const after = width === run.width && height === run.height ? run.rfbSequence : 0;
    const incremental = typeof api.copyFrameDelta === "function";
    const update = incremental ? api.copyFrameDelta(handle, after, run.pixels) : api.copyFrameSnapshot(handle, run.pixels);
    if (!update || update.bytes === -2) return;
    if (update.width !== width || update.height !== height) return;
    const rects = incremental ? update.rects : [{ x: 0, y: 0, width, height }];
    const full = !incremental || update.full;
    if (update.bytes > size || (full && update.bytes !== (incremental ? packed : size)) ||
        (incremental && (update.bytes !== update.requiredBytes || (full ? update.base !== 0 : update.base !== after))))
      throw errorInfo("Invalid RFB framebuffer update", "invalid-frame");
    const encoding = typeof info.encoding === "string" ? info.encoding : ({ 0: "Raw", 1: "CopyRect", 7: "Tight", 16: "ZRLE" })[info.encoding] ?? "Unavailable";
    const frame = { kind: "frame", width, height, full, encoding, videoMode: "none", sequence: ++run.frame,
      rectCount: rects.length, pixelBytes: update.bytes };
    const tiles = [];
    if (context) resizeCanvas(width, height, false);
    let offset = 0;
    for (const rect of rects) {
      const bytes = rect.width * rect.height * 4;
      if (context && (run.rgba?.length ?? 0) < bytes) run.rgba = new Uint8ClampedArray(bytes);
      const pixels = context ? run.rgba.subarray(0, bytes) : new Uint8ClampedArray(bytes);
      const stride = incremental ? rect.width * 4 : info.stride;
      for (let y = 0; y < rect.height; y++) {
        let src = offset + y * stride, dst = y * rect.width * 4;
        for (let x = 0; x < rect.width; x++, src += 4, dst += 4) {
          pixels[dst] = run.pixels[src + 2]; pixels[dst + 1] = run.pixels[src + 1];
          pixels[dst + 2] = run.pixels[src]; pixels[dst + 3] = 255;
        }
      }
      offset += bytes;
      if (context) context.putImageData(new ImageData(pixels, rect.width, rect.height), rect.x, rect.y);
      else tiles.push({ ...rect, pixels });
    }
    run.rfbSequence = update.sequence;
    run.width = width;
    run.height = height;
    if (context) emit(run, frame);
    else {
      run.awaitingFrame = { serial: frame.sequence };
      emit(run, { ...frame, tiles }, tiles.map(tile => tile.pixels.buffer));
    }
  }

  async function capture(request) {
    try {
      const blob = await canvas.convertToBlob({ type: "image/png" });
      const bytes = await blob.arrayBuffer();
      postMessage({ kind: "capture-result", request, bytes }, [bytes]);
    } catch (error) { postMessage({ kind: "capture-result", request, error: errorInfo(error, "capture-failed") }); }
  }

  // 顺序解码本次可靠画面的所有图块，然后一次提交给主线程。
  async function draw(run, visual) {
    const { width, height, rects, video } = visual;
    if (visual.unchanged) {
      emit(run, { kind: "visual-confirmed", resumeID: visual.resumeID });
      if (!context) schedule(run);
      return;
    }
    if (visual.isPreviewOnly) { updatePreview(run, visual); return; }
    const tiles = [], transfer = [];
    let committed = false;
    try {
      // 1. 解码所有图块；在视频失败时不改动已显示画面。
      for (const { data, kind, ...rect } of rects) {
        if (kind === "rgba") { tiles.push({ ...rect, pixels: data }); transfer.push(data.buffer); }
        else {
          const image = await createImageBitmap(new Blob([data], { type: `image/${kind}` }));
          tiles.push({ ...rect, image }); transfer.push(image);
        }
        if (session !== run) return;
      }
      if (video) {
        const frame = await decodeVideo(run, video);
        tiles.push({ ...video.region, image: frame }); transfer.push(frame);
      }
      if (session !== run) return;
      // 2. 提交画面和实际解码格式，再处理独立预览层。
      const partial = video && (video.region.width !== width || video.region.height !== height);
      const encoding = video ? `${partial ? "Hybrid " : ""}${{ h264: "H.264", h265: "H.265", av1: "AV1", vp8: "VP8", vp9: "VP9" }[video.codec]}${partial ? " + Exact" : ""}`
        : rects.some(rect => rect.kind === "jpeg") ? "JPEG" : "Exact";
      const frame = { kind: "frame", width, height, encoding, videoMode: video ? partial ? "region" : "full" : "none",
        full: visual.isFullFrame, sequence: ++run.frame, rectCount: tiles.length, resumeID: visual.resumeID };
      if (context) {
        paintFrame(width, height, frame.full, tiles);
        displayed(run, visual);
        emit(run, frame);
      } else {
        run.awaitingFrame = { serial: frame.sequence, sequence: visual.sequence, deliveryID: visual.deliveryID, width, height };
        emit(run, { ...frame, tiles }, transfer);
        committed = true;
      }
      run.width = width; run.height = height;
      updatePreview(run, visual);
    } finally { if (!committed) for (const tile of tiles) tile.image?.close(); }
  }

  function updatePreview(run, visual) {
    const { width, height, preview } = visual;
    if (width !== run.width || height !== run.height) return;
    // The SDK owns overlay sequence ordering. A reliable rect (even an
    // entire exact frame) may be older than an already displayed preview.
    // Only SDK-confirmed clears and geometry/grid resets may erase it.
    const reset = !!preview?.reset;
    const clear = [...(preview?.clear ?? [])]
      .map(({ x, y, width, height }) => ({ x, y, width, height }));
    const resize = previewContext && (previewCanvas.width !== width || previewCanvas.height !== height);
    if (reset || resize) {
      run.previewDecodes.clear();
      run.previewPending = [];
      run.previewPendingBytes = 0;
    }
    if (previewContext) {
      if (resize) {
        previewCanvas.width = width;
        previewCanvas.height = height;
      }
      if (reset) previewContext.clearRect(0, 0, width, height);
      else for (const rect of clear) previewContext.clearRect(rect.x, rect.y, rect.width, rect.height);
    } else if (reset || clear.length) emit(run, { kind: "preview-clear", reset, clear });
    const overlaps = (a,b) => a.x < b.x+b.width && b.x < a.x+a.width &&
      a.y < b.y+b.height && b.y < a.y+a.height;
    const incoming = [...clear, ...(preview?.rects ?? [])];
    for (const rect of incoming) {
      for (const pending of run.previewDecodes) {
        if (overlaps(rect,pending)) run.previewDecodes.delete(pending);
      }
    }
    if (incoming.length && run.previewPending.length) {
      const key=r=>`${r.x},${r.y},${r.width},${r.height}`;
      const replaced=new Set(incoming.map(key));
      run.previewPending = run.previewPending.filter(entry => {
        if (!replaced.has(key(entry.rect))) return true;
        run.previewPendingBytes -= entry.data.byteLength;
        return false;
      });
    }
    // Keep the latest independently coded cells instead of silently dropping
    // all cells after the first 32. Bound memory and real decode concurrency;
    // exact text tiles precede photographic preview when the decoder is busy.
    const tiles = [...(preview?.rects ?? [])].sort((a,b) => Number(b.kind==="png")-Number(a.kind==="png"));
    for (const {data,kind,...rect} of tiles) {
      if (kind !== "jpeg" && kind !== "png") continue;
      if ((run.previewPendingBytes+data.byteLength>512*1024 || run.previewPending.length>=4096) && kind==="png") {
        // Supersede older unstarted motion tiles before refusing exact UI.
        while (run.previewPendingBytes+data.byteLength>512*1024 || run.previewPending.length>=4096) {
          const index=run.previewPending.findIndex(entry=>entry.kind==="jpeg");
          if(index<0) break;
          run.previewPendingBytes-=run.previewPending[index].data.byteLength;
          run.previewPending.splice(index,1);
        }
      }
      if(run.previewPendingBytes+data.byteLength>512*1024 || run.previewPending.length>=4096) continue;
      run.previewPending.push({rect,kind,data});
      run.previewPendingBytes += data.byteLength;
    }
    pumpPreview(run);
  }

  function pumpPreview(run) {
    if(session!==run) return;
    while(run.previewActive<8 && run.previewPending.length) {
      const exact=run.previewPending.findIndex(entry=>entry.kind==="png");
      const {data,kind,rect}=run.previewPending.splice(exact>=0?exact:0,1)[0];
      run.previewPendingBytes -= data.byteLength;
      run.previewDecodes.add(rect);
      run.previewActive++;
      void createImageBitmap(new Blob([data], { type: kind === "png" ? "image/png" : "image/jpeg" })).then(image => {
        if (run.previewDecodes.delete(rect) && session === run) {
          if (!previewContext) { emit(run, { kind: "preview", rect, image }, [image]); return; }
          try { previewContext.drawImage(image, rect.x, rect.y, rect.width, rect.height); }
          finally { image.close(); }
        } else image.close();
      }, () => run.previewDecodes.delete(rect)).finally(()=>{
        run.previewActive--;
        pumpPreview(run);
      });
    }
  }

  async function decodeVideo(run, packet) {
    let timer;
    try {
      if (!run.codecs.includes(packet.codec)) throw errorInfo("Unnegotiated video codec", "unsupported");
      if (!run.decoder || packet.needsDecoderReset || run.decoderCodec !== packet.codec) {
        if (run.decoder?.state !== "closed") run.decoder?.close();
        const decoder = new VideoDecoder({
          output: frame => {
            if (run.decoder === decoder && run.videoOutput?.timestamp === frame.timestamp) run.videoOutput.resolve(frame);
            else frame.close();
          },
          error: error => {
            if (run.decoder !== decoder) return;
            if (run.videoOutput) run.videoOutput.reject(error);
            else fail(run, new VideoError(error));
          },
        });
        run.decoder = decoder;
        run.decoderCodec = packet.codec;
        decoder.configure(configs[packet.codec]);
      }
      const timestamp = packet.timeScale ? Number(BigInt(packet.pts) * 1000000n / BigInt(packet.timeScale)) : ++run.codecTimestamp;
      const data = new Uint8Array(packet.config.length + packet.data.length);
      data.set(packet.config); data.set(packet.data, packet.config.length);
      return await new Promise((resolve, reject) => {
        run.videoOutput = { timestamp, resolve, reject };
        timer = setTimeout(() => reject(new VideoError(errorInfo("Desktop video decode timed out", "video-decode-timeout"))), run.videoDecodeTimeoutMs);
        run.decoder.decode(new EncodedVideoChunk({ data, timestamp, type: packet.keyframe ? "key" : "delta" }));
      });
    } catch (error) { throw new VideoError(error); }
    finally { clearTimeout(timer); run.videoOutput = undefined; }
  }

  function fail(run, error) {
    if (session !== run) return;
    emit(run, { kind: error instanceof VideoError ? "videoerror" : "error", error: errorInfo(error) });
    close();
  }
  function close() {
    if (!session) return;
    const run = session;
    session = undefined;
    run.previewDecodes.clear(); run.previewPending = []; run.previewPendingBytes = 0;
    clearTimeout(run.congestionTimer);
    run.transport?.close();
    run.videoOutput?.reject(errorInfo("Video decoder closed", "closed"));
    if (run.decoder?.state !== "closed") run.decoder?.close();
    previewContext?.clearRect(0, 0, previewCanvas.width, previewCanvas.height);
    if (run.handle) {
      if (run.native) for (const lane of run.lanes) if (!run.ended.has(lane)) run.api.endNativeLane(run.handle, laneIDs[lane]);
      run.api.onChange(run.handle, null);
      run.api.close(run.handle);
    }
  }

  // 可靠字节有队列限额，独立预览允许丢包。
  function enqueueBytes(run, lane, data) {
    if (!run.lanes.includes(lane) || run.ending.has(lane) || run.ended.has(lane)) return;
    if (lane === "preview") {
      if (data.length <= 8192 && run.preview.length < 8) run.preview.push(data);
    } else {
      run.queued += data.length;
      if (run.queued > run.maxQueuedBytes) { fail(run, errorInfo("Desktop receive queue is full", "backpressure")); return; }
      run.pending[lane].push(data);
    }
  }

  // 小图关闭只结束这一条可丢通道；主流仍接收画面和输入。
  function closePreview(run) {
    if (run.ended.has("preview")) return;
    run.ended.add("preview");
    run.ending.delete("preview");
    run.preview.length = 0;
    run.api.endNativeLane(run.handle, laneIDs.preview);
    if (run.transport) run.transport.closePreview();
    else emit(run, { kind: "preview-closed" });
  }

  function endLanes(run, reason, lane) {
    const all = lane !== "preview";
    for (const id of all ? run.lanes : [lane]) if (!run.ended.has(id)) run.ending.add(id);
    if (all) { run.transportClosed = true; run.closeReason = reason ? errorInfo(reason, "transport-failed") : undefined; }
    schedule(run);
  }

  self.onmessage = ({ data: event }) => {
    if (event.kind === "init") {
      try {
        canvas = event.canvas;
        context = canvas.getContext("2d", { alpha: false });
        if (!context) throw errorInfo("Worker Canvas2D is unavailable", "unsupported");
        previewCanvas = event.preview;
        previewContext = previewCanvas?.getContext("2d");
      } catch (error) { postMessage({ kind: "worker-init-error", error: errorInfo(error, "worker-init-failed") }); }
      return;
    }
    if (event.kind === "clear") {
      if (canvas) { canvas.width = 1; canvas.height = 1; }
      if (previewCanvas) { previewCanvas.width = 1; previewCanvas.height = 1; }
      return;
    }
    if (event.kind === "capture") { void capture(event.request); return; }
    if (event.kind === "prepare") {
      const { generation } = event;
      void loadSDK(event.options).then(sdkVersions).then(
        versions => postMessage({ kind: "prepared", generation, ...versions }),
        error => postMessage({ kind: "worker-init-error", generation, error: errorInfo(error) }),
      );
      return;
    }
    if (event.kind === "startSession") { void open(event.generation, event.options); return; }
    const run = session;
    if (!run || run.generation !== event.generation) return;
    if (event.kind === "closeSession") { close(); return; }
    if (event.kind === "status") {
      try { emit(run, { kind: "result", request: event.request, value: run.handle ? run.api.status(run.handle) : null }); }
      catch (error) { emit(run, { kind: "result", request: event.request, error: errorInfo(error) }); }
      return;
    }
    if (event.kind === "lane-end") {
      endLanes(run, event.reason, event.lane);
      return;
    } else if (event.kind === "frame-drawn" && run.awaitingFrame?.serial === event.sequence) {
      if (run.native) displayed(run, run.awaitingFrame);
      run.awaitingFrame = undefined;
      schedule(run);
      return;
    } else if (event.kind === "bytes") {
      enqueueBytes(run, event.lane, event.data);
    } else if (event.kind === "input") {
      const key = event.moveKey;
      if (key) {
        const touch = key.startsWith("touch:");
        // 只移除队尾连续移动区间内的同组旧帧；最新坐标留在队尾。
        for (let i = run.inputs.length - 1; i >= 0; i--) {
          const prior = run.inputs[i].moveKey;
          if (prior === key) { run.inputs.splice(i, 1); break; }
          if (!touch || !prior?.startsWith("touch:")) break;
        }
      }
      if (run.inputs.length >= 1024) { fail(run, errorInfo("Desktop input queue is full", "backpressure")); return; }
      run.inputs.push(event);
    }
    schedule(run);
  };
})();
