const specialKeys = {
  Backspace: 0xff08, Tab: 0xff09, Enter: 0xff0d, Escape: 0xff1b,
  Home: 0xff50, ArrowLeft: 0xff51, ArrowUp: 0xff52, ArrowRight: 0xff53,
  ArrowDown: 0xff54, PageUp: 0xff55, PageDown: 0xff56, End: 0xff57,
  Insert: 0xff63, Delete: 0xffff, Pause: 0xff13, PrintScreen: 0xff61,
  CapsLock: 0xffe5, NumLock: 0xff7f, ScrollLock: 0xff14, ContextMenu: 0xff67,
};
const modifiers = { Shift: [0xffe1, 0xffe2], Control: [0xffe3, 0xffe4],
  Alt: [0xffe9, 0xffea], Meta: [0xffeb, 0xffec], AltGraph: [0xfe03, 0xfe03] };
export function keysym(event) {
  if (event.isComposing || event.key === "Dead" || event.key === "Unidentified") return 0;
  if (Object.hasOwn(modifiers, event.key)) return modifiers[event.key][event.location === 2 ? 1 : 0];
  if (Object.hasOwn(specialKeys, event.key)) return specialKeys[event.key];
  if (/^F([1-9]|1[0-9]|2[0-4])$/.test(event.key)) return 0xffbd + Number(event.key.slice(1));
  const characters = [...event.key];
  if (characters.length !== 1) return 0;
  const code = characters[0].codePointAt(0);
  if (code < 0x20 || code === 0x7f) return 0;
  return code <= 0xff ? code : 0x01000000 | code;
}
export const mouseButtons = buttons => (buttons & 1) | ((buttons & 2) << 1) | ((buttons & 4) >> 1);

// Normalize browser WheelEvent deltas as a viewer policy, not as a
// universal conversion between OS pixels and wheel hardware. Keep both
// axes and fractional remainders instead of losing sub-detent input.
export function createWheelForwarder({capabilities,sendScroll,pulse,signal,environment=globalThis}) {
  let x=0,y=0,unit=-1, timer,last;
  const finish=()=>{
    if (timer!==undefined) environment.clearTimeout(timer);
    timer=undefined;
    if (unit===1 && last && (capabilities()&1)) sendScroll(last.x,last.y,1,0,0,true);
    last=undefined;
  };
  signal?.addEventListener("abort",()=>{if(timer!==undefined) environment.clearTimeout(timer);},{once:true});
  return (point,dx,dy,buttons)=>{
    const caps=capabilities(),next=(caps&1)?1:(caps&2)?2:0;
    if (unit!==next) { finish();x=y=0;unit=next; }
    const scale=unit===1?1:unit===2?120/40:1/40;
    x+=dx*scale;y+=dy*scale;
    const ix=Math.max(-32767,Math.min(32767,Math.trunc(x)));
    const iy=Math.max(-32767,Math.min(32767,Math.trunc(y)));
    if (unit) {
      if (!ix&&!iy) return true;
      if (!sendScroll(point.x,point.y,unit,ix,iy,false)) return false;
      x-=ix;y-=iy;
      if(unit===1) {
        last=point;
        if(timer!==undefined) environment.clearTimeout(timer);
        timer=environment.setTimeout(finish,100);
      }
      return true;
    }
    // Standard RFB: accumulate whole pulses on each axis. Bound per event
    // to keep extreme wheel devices from monopolizing input dispatch.
    for (const axis of ["x","y"]) {
      let value=axis==="x"?x:y;
      for(let n=0;n<16&&Math.abs(value)>=1;n++) {
        const positive=value>0, bit=axis==="x"?(positive?64:32):(positive?16:8);
        if(!pulse(point,buttons,bit)) return false;
        value+=positive?-1:1;
        if(axis==="x") x=value;else y=value;
      }
    }
    return true;
  };
}

// 绑定 SDK 默认画布的原始键盘和指针事件。
export function bindCanvasInput({ canvas, signal, keys, pointer, canInput, focused, sendKey, sendPointer, sendScroll, scrollCapabilities, nativePointer, position, releaseInputs, buttonMask, digitizer, fail, bindPointer }) {
    const on = (name, fn, options = {}) => canvas.addEventListener(name, fn, { ...options, signal });
    on("keydown", event => {
      if (!canInput() || !focused()) return;
      const id = event.code || event.key, key = keys.get(id) || keysym(event);
      if (!key) return;
      if (keys.has(id)) { event.preventDefault(); return; }
      if (sendKey(key, true)) { keys.set(id, key); event.preventDefault(); }
    });
    on("keyup", event => {
      const id = event.code || event.key, key = keys.get(id);
      if (!key) return;
      if (!sendKey(key, false)) fail("Key release failed; session closed for safety");
      keys.delete(id); event.preventDefault();
    });
    on("blur", () => releaseInputs());
    if (!bindPointer) return;
    on("pointerdown", event => {
      if (nativePointer(event,"down")) return;
      if (!canInput() || !event.isPrimary) return;
      const p = position(event); if (!p) return;
      canvas.focus({ preventScroll: true });
      const mask = mouseButtons(event.buttons & 7);
      if (sendPointer(p.x, p.y, mask)) {
        pointer.id = event.pointerId;
        try { canvas.setPointerCapture(event.pointerId); } catch { /* no capture for synthetic events */ }
        event.preventDefault();
      }
    });
    on("pointermove", event => {
      if (nativePointer(event,"move")) return;
      if (!canInput() || !focused() || !event.isPrimary || (pointer.id !== null && pointer.id !== event.pointerId)) return;
      const p = position(event); if (p) sendPointer(p.x, p.y, mouseButtons(event.buttons & 7));
    });
    on("pointerup", event => {
      if (nativePointer(event,"up")) return;
      if (!canInput() || !event.isPrimary) return;
      const p = position(event), mask = mouseButtons(event.buttons & 7);
      if (p && !sendPointer(p.x, p.y, mask)) {
        fail("Pointer release failed; session closed for safety"); return;
      }
      if (!mask && pointer.id !== null) {
        const id = pointer.id; pointer.id = null;
        if (canvas.hasPointerCapture(id)) canvas.releasePointerCapture(id);
      }
      event.preventDefault();
    });
    on("pointerleave", event => { nativePointer(event,"leave"); });
    on("pointercancel", event => { if (!nativePointer(event,"cancel")) releaseInputs(); });
    on("lostpointercapture", event => {
      const d=digitizer();
      const b=d?.find(event.pointerId);
      if (b) { if (b.local.get(event.pointerId)?.down) d.cancel(event.pointerId); }
      else if (pointer.id !== null && (!d || !["touch","pen"].includes(event.pointerType))) releaseInputs();
    });
    on("contextmenu", event => { if (canInput() && focused()) event.preventDefault(); });
    const wheelForward=createWheelForwarder({capabilities:scrollCapabilities??(()=>0),sendScroll,signal,pulse:(p,base,bit)=>{
      if(!sendPointer(p.x,p.y,base|bit)) return false;
      if(!sendPointer(p.x,p.y,base)) {fail("Wheel release failed; session closed for safety");return false;}
      return true;
    }});
    on("wheel", event => {
      if (!canInput() || !focused()) return;
      const p=position(event);if(!p)return;
      const scale=event.deltaMode===1?16:event.deltaMode===2?canvas.clientHeight:1;
      if(wheelForward(p,event.deltaX*scale,event.deltaY*scale,buttonMask()&7)) event.preventDefault();
    }, {passive:false});
}

/** Bind optional viewport gestures, keyboard, and IME to host-provided elements. */
export function bindDesktopInput({ viewer, surface: stage, keyboardTarget, imeTarget: keyboard,
  getViewport, getPointer = () => null, touchMode = () => "direct", canInput = () => viewer.state.inputEnabled,
  changeZoom = () => {}, panView = () => {}, onPointer = () => {}, onPointerKind = () => {},
  scheduleOutputSize = () => {}, onModifiers = () => {}, onInputError = () => {}, onEscape = () => false,
  signal = new AbortController().signal, environment = globalThis,
}) {
  let mouseDrag, touchGesture, penContact, lastInputType;
  let composing = false, compositionCommit = "";
  const touches = new Map(), directContacts = new Set(), pendingModifiers = new Set(), keys = new Map();
  const getKeyboardTarget = () => typeof keyboardTarget === "function" ? keyboardTarget() : keyboardTarget ?? stage;
  const onSurface = (name, fn, options) => stage.addEventListener(name, fn, { ...options, signal });
  const onIME = (name, fn) => keyboard?.addEventListener(name, fn, { signal });
  const clamp = (value, min, max) => Math.max(min, Math.min(max, value));
  const distance = (a, b) => Math.hypot(b.x - a.x, b.y - a.y);
  const midpoint = (a, b) => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 });
  const pointOf = event => ({ x: event.clientX, y: event.clientY });
  const isZoomed = () => { const { width, height, viewWidth, viewHeight, scale } = getViewport(); return width * scale > viewWidth + 1 || height * scale > viewHeight + 1; };
  function remotePoint(point, bounded = false) {
    const { width, height, scale, x: vx, y: vy } = getViewport();
    if (!width) return null;
    const rect = stage.getBoundingClientRect(), origin = { x: vx, y: vy };
    const x = (point.x - rect.left - origin.x) / scale;
    const y = (point.y - rect.top - origin.y) / scale;
    if (!bounded && (x < 0 || y < 0 || x >= width || y >= height)) return null;
    return { x: clamp(x, 0, width - 1), y: clamp(y, 0, height - 1) };
  }
  function sendPointer(point, buttons = 0, wheel = 0) {
    if (!point || !canInput()) return false;
    if (!viewer.sendPointer(point.x, point.y, buttons, wheel)) return false;
    onPointer(point, lastInputType);
    return true;
  }
  function clickPointer(point, button) {
    if (sendPointer(point, button)) sendPointer(point);
  }
  function pointerForTrackpad() {
    const { viewWidth, viewHeight } = getViewport();
    return getPointer() ?? remotePoint({ x: stage.getBoundingClientRect().left + viewWidth / 2, y: stage.getBoundingClientRect().top + viewHeight / 2 }, true);
  }

  // 处理鼠标的直接坐标和本地画面拖动。
  function handleMouse(event) {
    const point = pointOf(event);
    lastInputType = "mouse";
    onPointerKind(lastInputType);
    stage.dataset.mouseHover = String(canInput() && !!remotePoint(point));
    // 1. 捕获画面拖动或远端按钮拖动。
    if (event.type === "pointerdown") {
      const pan = isZoomed() && (event.altKey || (!canInput() && event.button === 0) || (event.button === 1 && !canInput()));
      const remote = !pan && remotePoint(point);
      if (!pan && (!remote || !canInput())) return;
      event.preventDefault();
      stage.setPointerCapture(event.pointerId);
      mouseDrag = { id: event.pointerId, pan, point };
      stage.dataset.drag = String(pan);
      if (!pan) {
        if (!keyboard || keyboard.hidden) getKeyboardTarget()?.focus({ preventScroll: true });
        sendPointer(remote, mouseButtons(event.buttons));
      }
      return;
    }
    // 2. 拖动中持续更新；鼠标悬停也同步坐标。
    if (event.type === "pointermove") {
      if (mouseDrag?.pan) {
        panView(point.x - mouseDrag.point.x, point.y - mouseDrag.point.y);
        mouseDrag.point = point;
      } else sendPointer(remotePoint(point, !!mouseDrag), mouseButtons(event.buttons));
      return;
    }
    if (mouseDrag?.id !== event.pointerId) return;
    if (!mouseDrag.pan) sendPointer(remotePoint(point, true), mouseButtons(event.buttons));
    if (event.buttons) return;
    mouseDrag = undefined;
    stage.dataset.drag = "false";
    scheduleOutputSize();
  }

  const touchSlop = 7, longPressDelay = 460;
  function beginTouch(event) {
    if (!getViewport().width || touches.size >= 2) return;
    const now = performance.now(), point = pointOf(event);
    if (event.target.closest("button, input, select, textarea, form")) return;
    event.preventDefault();
    stage.setPointerCapture(event.pointerId);
    touches.set(event.pointerId, { start: point, point });
    lastInputType = "touch";
    stage.dataset.mouseHover = "false";
    onPointerKind(lastInputType);
    if (!touchGesture) {
      const gesture = touchGesture = { startedAt: now, moved: false, down: false, pair: null };
      if (touchMode() === "trackpad" && canInput()) {
        gesture.hold = setTimeout(() => {
          if (touchGesture !== gesture || gesture.moved) return;
          gesture.down = sendPointer(pointerForTrackpad(), 1);
        }, longPressDelay);
      }
    }
    if (touches.size !== 2) return;
    clearTimeout(touchGesture.hold);
    if (touchGesture.down) sendPointer(getPointer());
    const [a, b] = [...touches.values()].map(touch => touch.point);
    touchGesture.down = false;
    touchGesture.pair = { startCenter: midpoint(a, b), center: midpoint(a, b), initialGap: distance(a, b), gap: distance(a, b), wheel: 0, kind: "" };
  }

  // 用同一帧里的两个触点区分捏合、滚轮和平移。
  function moveTouchPair() {
    // 1. 更新中心点和间距，固定本次手势类型。
    const { pair } = touchGesture;
    const { scale } = getViewport();
    pair.frame = 0;
    if (touches.size !== 2) return;
    const [a, b] = [...touches.values()].map(item => item.point);
    const gap = distance(a, b), center = midpoint(a, b);
    const pinchDistance = Math.abs(gap - pair.initialGap);
    const travel = distance(center, pair.startCenter);
    if (!pair.kind && pinchDistance >= 10 && pinchDistance > travel * 0.65) pair.kind = "pinch";
    if (!pair.kind && travel > 12) {
      const horizontal = Math.abs(center.x - pair.startCenter.x) > 1.25 * Math.abs(center.y - pair.startCenter.y);
      pair.kind = touchMode() === "trackpad" && canInput() && !(horizontal && isZoomed()) ? "scroll" : "pan";
    }
    if (!pair.kind) return;
    // 2. 应用本地视图变化或发送远端滚轮 tick。
    const dx = center.x - pair.center.x, dy = center.y - pair.center.y;
    if (pair.kind === "pinch" && pair.gap > 0) {
      changeZoom(clamp(scale * gap / pair.gap, getViewport().minScale, getViewport().maxScale), pair.center, dx, dy);
    } else if (pair.kind === "pan") panView(dx, dy);
    else {
      pair.wheel += dy;
      while (Math.abs(pair.wheel) >= 24) {
        const down = pair.wheel > 0;
        sendPointer(pointerForTrackpad(), 0, down ? 8 : 16);
        pair.wheel += down ? -24 : 24;
      }
    }
    pair.center = center;
    pair.gap = gap;
  }

  // 记录触点，并更新单指或双指手势。
  function moveTouch(event) {
    // 1. 记录触点，双指在下一动画帧统一派发。
    const { width, height, scale } = getViewport();
    const touch = touches.get(event.pointerId);
    if (!touch || !touchGesture) return;
    const gesture = touchGesture, last = touch.point;
    touch.point = pointOf(event);
    if (gesture.pair) {
      if (!gesture.pair.frame && touches.size === 2) gesture.pair.frame = requestAnimationFrame(moveTouchPair);
      return;
    }
    // 2. 单指先越过点击容差，再派发相对坐标或直接拖动。
    const firstMove = !gesture.moved;
    if (firstMove && distance(touch.start, touch.point) < touchSlop && !gesture.down) return;
    gesture.moved = true;
    clearTimeout(gesture.hold);
    const origin = firstMove ? touch.start : last;
    const dx = touch.point.x - origin.x, dy = touch.point.y - origin.y;
    if (!canInput()) {
      if (isZoomed()) panView(dx, dy);
    } else if (touchMode() === "trackpad") {
      const current = pointerForTrackpad(), gain = 1.15 / Math.max(scale, 0.28);
      sendPointer({ x: clamp(current.x + dx * gain, 0, width - 1), y: clamp(current.y + dy * gain, 0, height - 1) }, gesture.down ? 1 : 0);
    } else {
      if (firstMove) gesture.down = sendPointer(remotePoint(touch.start), 1);
      if (gesture.down) sendPointer(remotePoint(touch.point, true), 1);
    }
  }

  function endTouch(event) {
    const touch = touches.get(event.pointerId), gesture = touchGesture;
    if (!touch || !gesture) return;
    if (event.type === "pointercancel" || event.type === "lostpointercapture") {
      cancelPointers();
      return;
    }
    if (gesture.pair?.frame) {
      cancelAnimationFrame(gesture.pair.frame);
      moveTouchPair();
    }
    touches.delete(event.pointerId);
    clearTimeout(gesture.hold);
    if (gesture.pair) {
      if (touches.size) return;
      if (!gesture.pair.kind && !gesture.moved && performance.now() - gesture.startedAt < 330 && touchMode() === "trackpad") clickPointer(pointerForTrackpad(), 4);
    } else if (gesture.down) {
      sendPointer(touchMode() === "trackpad" ? getPointer() : remotePoint(pointOf(event), true));
    } else if (!gesture.moved) {
      clickPointer(touchMode() === "trackpad" ? pointerForTrackpad() : remotePoint(pointOf(event)), 1);
    }
    touchGesture = undefined;
    scheduleOutputSize();
  }
  function cancelPointers() {
    clearTimeout(touchGesture?.hold);
    if (touchGesture?.pair?.frame) cancelAnimationFrame(touchGesture.pair.frame);
    if (touchGesture?.down || (mouseDrag && !mouseDrag.pan)) sendPointer(getPointer());
    const ids = [...touches.keys(), ...directContacts, mouseDrag?.id, penContact?.pointerId].filter(id => id !== undefined);
    if (penContact) viewer.sendDigitizerPointer(penContact, 4, 0, 0);
    penContact = undefined;
    for (const id of directContacts) viewer.sendTouch(id, 4, 0, 0);
    touchGesture = mouseDrag = undefined;
    touches.clear();
    directContacts.clear();
    for (const id of ids) if (stage.hasPointerCapture(id)) stage.releasePointerCapture(id);
    stage.dataset.drag = "false";
    stage.dataset.mouseHover = "false";
  }
  // 直触模式把设备原始触点发给支持多点输入的远端。
  function handleNativeTouch(event) {
    // 1. 直触由远端解释手势；触控板和只读模式仍在本地处理捏合。
    const id = event.pointerId;
    if (!directContacts.has(id) && !(event.pointerType === "touch" && touchMode() === "direct" && canInput() && viewer.state.nativeTouch)) return false;
    const phase = { pointerdown: 1, pointermove: 2, pointerup: 3, pointercancel: 4, lostpointercapture: 4 }[event.type];
    const point = remotePoint(pointOf(event), phase !== 1);
    if (!phase || (phase === 1 && !point) || (phase > 1 && !directContacts.has(id))) return true;
    // 2. 转发触点编号；终止阶段释放本地捕获后的自动事件直接忽略。
    event.preventDefault();
    lastInputType = "touch";
    stage.dataset.mouseHover = "false";
    if (phase === 1) {
      if (!viewer.sendDigitizerPointer(event, phase, point.x, point.y)) return true;
      stage.setPointerCapture(id);
      directContacts.add(id);
    } else {
      viewer.sendDigitizerPointer(event, phase, point?.x ?? 0, point?.y ?? 0);
      if (phase >= 3) { directContacts.delete(id); scheduleOutputSize(); }
    }
    return true;
  }
  // 手写笔保留浏览器提供的压力、倾角、橡皮擦和侧键。
  function handlePen(event) {
    // 1. 按接触、悬停和离开选择原生阶段。
    if (event.pointerType !== "pen" || !viewer.state.nativePen || !canInput()) return false;
    const captured = penContact?.pointerId === event.pointerId;
    const phase = { pointerdown: 1, pointermove: captured ? 2 : 5, pointerup: 3, pointercancel: 4, lostpointercapture: 4, pointerleave: 6 }[event.type];
    const point = remotePoint(pointOf(event), captured);
    if (!phase || (phase === 4 && !captured) || (phase === 6 && captured) || (!point && phase < 3)) return true;
    // 2. 记录和释放本地捕获；悬停不更改焦点。
    event.preventDefault();
    if (!viewer.sendDigitizerPointer(event, phase, point?.x ?? 0, point?.y ?? 0)) return true;
    if (phase === 1) {
      penContact = event;
      stage.setPointerCapture(event.pointerId);
    } else if (phase === 3 || phase === 4) { penContact = undefined; scheduleOutputSize(); }
    return true;
  }
  for (const type of ["pointerdown", "pointermove", "pointerup", "pointercancel", "lostpointercapture"]) {
    onSurface(type, event => {
      if (event.type === "pointerdown" && event.target.closest("form")) return;
      if (handlePen(event) || handleNativeTouch(event)) return;
      if (event.pointerType === "touch" || touches.has(event.pointerId)) {
        if (type === "pointerdown") beginTouch(event);
        else if (type === "pointermove") moveTouch(event);
        else endTouch(event);
      } else if (type === "pointercancel" || type === "lostpointercapture") {
        if (mouseDrag?.id === event.pointerId) cancelPointers();
      } else if (event.type !== "pointerdown" || event.isPrimary) handleMouse(event);
    });
  }
  onSurface("pointerleave", event => { handlePen(event); stage.dataset.mouseHover = "false"; });
  onSurface("contextmenu", event => {
    if (getViewport().width && event.target === getKeyboardTarget()) event.preventDefault();
  });
  const wheelForward=createWheelForwarder({capabilities:()=>viewer.scrollCapabilities??0,
    sendScroll:(...args)=>viewer.sendScroll(...args),pulse:sendPointer,signal,environment});
  onSurface("wheel", event => {
    const { width, viewHeight, scale } = getViewport();
    if (!width || event.target.closest("form")) return;
    const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? viewHeight : 1;
    const dx = event.deltaX * unit, dy = event.deltaY * unit;
    if (event.ctrlKey || event.metaKey) {
      event.preventDefault();
      changeZoom(clamp(scale * Math.exp(-dy / 500), getViewport().minScale, getViewport().maxScale), pointOf(event));
    } else if (isZoomed() && (event.altKey || !canInput())) {
      event.preventDefault();
      panView(-dx, -dy);
    } else {
      const remote = remotePoint(pointOf(event));
      if (!remote || !canInput()) return;
      event.preventDefault();
      if(!wheelForward(remote,dx,dy,mouseButtons(event.buttons))) onInputError("Couldn’t send scroll to the remote desktop.");
    }
  }, { passive: false });

  // 将待用修饰键与下一次按键一并发送。
  function sendKeyboardKeys(keys, includeModifiers = true) {
    // 1. 合并组合键并清空一次性修饰键。
    const combined = includeModifiers ? [...pendingModifiers, ...keys] : keys;
    clearModifiers();
    // 2. 发送并报告未受理的操作。
    if (canInput() && !viewer.sendKeys(combined)) onInputError("Couldn’t send keys to the remote desktop.");
  }
  function clearModifiers() {
    pendingModifiers.clear();
    onModifiers(pendingModifiers);
  }
  function sendKeyboardText(text) {
    if (!canInput()) return;
    if (!pendingModifiers.size && viewer.typeText(text)) return;
    for (const character of text) {
      const key = character === "\n" ? "Enter" : character === "\t" ? "Tab" : character;
      if (key === "\r") continue;
      sendKeyboardKeys([key]);
    }
  }

  const keyboardSentinel = "\u200B";
  function resetKeyboard() {
    keyboard.value = keyboardSentinel;
    keyboard.setSelectionRange(1, 1);
  }
  onIME("compositionstart", () => { composing = true; });
  onIME("compositionend", event => {
    composing = false;
    compositionCommit = event.data;
    setTimeout(() => { compositionCommit = ""; }, 0);
    sendKeyboardText(event.data);
    resetKeyboard();
  });
  onIME("keydown", event => {
    if (composing || event.isComposing || event.keyCode === 229) return;
    const key = event.key;
    if (key === "Escape" && onEscape()) {
      event.preventDefault();
      return;
    }
    if (["Backspace", "Delete", "Enter", "Tab", "Escape", "ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End", "PageUp", "PageDown"].includes(key) || /^F\d{1,2}$/.test(key)) {
      event.preventDefault();
      sendKeyboardKeys([key]);
    } else if ((event.ctrlKey || event.altKey || event.metaKey) && [...key].length === 1 && !((event.ctrlKey || event.metaKey) && key.toLowerCase() === "v")) {
      event.preventDefault();
      const keys = [];
      if (event.ctrlKey) keys.push("Control");
      if (event.altKey) keys.push("Alt");
      if (event.metaKey) keys.push("Meta");
      if (event.shiftKey) keys.push("Shift");
      sendKeyboardKeys([...keys, key]);
    }
  });
  onIME("input", event => {
    if (composing || event.isComposing) return;
    if (event.inputType?.startsWith("delete")) sendKeyboardKeys([event.inputType.includes("Forward") ? "Delete" : "Backspace"]);
    else if (event.inputType === "insertLineBreak" || event.inputType === "insertParagraph") sendKeyboardKeys(["Enter"]);
    else if (event.data !== compositionCommit || !compositionCommit) {
      sendKeyboardText(event.data ?? keyboard.value.replace(keyboardSentinel, ""));
    }
    compositionCommit = "";
    resetKeyboard();
  });
  onIME("paste", event => {
    event.preventDefault();
    sendKeyboardText(event.clipboardData.getData("text/plain"));
  });


  // Delegate keyboard events to the surface so canvas replacement needs no duplicate listeners.
  onSurface("keydown", event => {
    if (event.target !== getKeyboardTarget() || event.target === keyboard || !canInput()) return;
    const id = event.code || event.key, key = keysym(event);
    if (!key) return;
    if (keys.has(id) || viewer.sendKey(key, true)) { keys.set(id, key); event.preventDefault(); }
  });
  onSurface("keyup", event => {
    const id = event.code || event.key, key = keys.get(id);
    if (event.target !== getKeyboardTarget() || !key) return;
    keys.delete(id);
    viewer.sendKey(key, false);
    event.preventDefault();
  });
  function release() {
    for (const key of keys.values()) viewer.sendKey(key, false);
    keys.clear();
    cancelPointers();
    clearModifiers();
  }
  onSurface("focusout", event => { if (event.target === getKeyboardTarget()) release(); });
  environment.window.addEventListener("blur", release, { signal });
  environment.document.addEventListener("visibilitychange", () => { if (environment.document.hidden) release(); }, { signal });
  viewer.addEventListener("state", ({ detail }) => { if (!detail.inputEnabled) release(); }, { signal });
  viewer.addEventListener("canvaschange", release, { signal });
  signal.addEventListener("abort", release, { once: true });
  return {
    cancelPointers, sendKeys: sendKeyboardKeys,
    resetIME() { composing = false; compositionCommit = ""; clearModifiers(); if (keyboard) resetKeyboard(); },
    toggleModifier(key) { if (pendingModifiers.has(key)) pendingModifiers.delete(key); else pendingModifiers.add(key); onModifiers(pendingModifiers); },
    get dragging() { return Boolean(mouseDrag || touchGesture); },
    get panning() { return Boolean(mouseDrag?.pan || touchGesture?.pair); },
    get interacting() { return Boolean(mouseDrag || touches.size || directContacts.size || penContact); },
  };
}
