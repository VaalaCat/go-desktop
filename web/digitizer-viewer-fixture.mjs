// Deterministic default-viewer lifecycle exercised with a deliberately delayed
// capability/geometry API and an observable native-input sink. This is not a
// physical device test or a claim about application injection.
import { DesktopViewer } from "./desktop-viewer.js";

const sleep = ms => new Promise(r => setTimeout(r,ms));
const assert = (ok,msg) => { if (!ok) throw Error(msg); };
async function until(check, description) {
  const deadline = performance.now()+3000;
  while (!check()) {
    if (performance.now()>deadline) throw Error("Timeout: "+description);
    await sleep(2);
  }
}
const touchFlag = 2**48, penFlag = 2**49;

function peer(features = touchFlag+penFlag) {
  const state = { sequence:1, width:100, height:80, geometry:1, queries:[], events:[], active:new Map(), pen:null, attempts:0, blockCancel:false, errors:[], closed:false };
  const api = {
    abiVersion:1,
    onChange(_, fn) { state.changed = fn; },
    createNativeClient() { state.closed=false; return 1; },
    status() { return {status:state.closed?3:2,outputReady:0}; },
    desktopCapabilities() { return features; },
    frameInfo() { return {width:state.width,height:state.height,stride:state.width*4,sequence:state.sequence}; },
    copyFrameSnapshot(id,pixels) { pixels.fill(0); for(let i=3;i<pixels.length;i+=4)pixels[i]=255;return {...this.frameInfo(id),bytes:pixels.length}; },
    feed() { return 0; }, drain(){return 0;},
    takeOperationError() { return state.errors.shift()??null; },
    nativeDigitizer(id, sequence) { return new Promise((resolve,reject)=>state.queries.push({sequence,resolve,reject})); },
    sendKey(id,key,down) { state.events.push({kind:"key",key,down});return 0; },
    sendPointer(id,x,y,mask,width,height) { assert(width>0 && height>0,"displayed size missing from mouse event");state.events.push({kind:"mouse",x,y,mask});return 0; },
    sendClipboard(){return 0;},
    sendTouchFrame(id,json) {
      const frame=JSON.parse(json);
      for(const c of frame.Contacts) {
        if(c.Phase===4&&state.blockCancel){state.attempts++;state.blockCancel=false;queueMicrotask(()=>state.changed?.());return -3;}
        assert(typeof frame.Geometry.Generation==="string","geometry token lost");
        const active=state.active.has(c.ID);
        if(c.Phase===1){assert(!active,"duplicate down");state.active.set(c.ID,c.Position);}
        if(c.Phase===2){assert(active,"move of missing touch");state.active.set(c.ID,c.Position);}
        if(c.Phase===3||c.Phase===4){assert(active,"release of missing touch");state.active.delete(c.ID);}
        state.events.push({kind:"touch",...c,geometry:frame.Geometry.Generation});
      }
      return 0;
    },
    sendPenEvent(id,json) {
      const p=JSON.parse(json);
      if(p.Phase===1){assert(!state.pen?.down,"duplicate pen down");state.pen={id:p.ID,down:true};}
      if(p.Phase===2){assert(state.pen?.id===p.ID&&state.pen.down,"pen move without down");}
      if(p.Phase===3){assert(state.pen?.id===p.ID&&state.pen.down,"pen Up without down");state.pen.down=false;}
      if(p.Phase===5){assert(!state.pen?.down,"hover while contact");state.pen={id:p.ID,down:false};}
      if(p.Phase===4||p.Phase===6){assert(state.pen?.id===p.ID,"pen release without tool");state.pen=null;}
      state.events.push({kind:"pen",...p});
      return 0;
    },
    close() { state.closed=true;state.active.clear();state.pen=null; },
  };
  return { state, api, socketFactory:()=>({readyState:1,bufferedAmount:0,send(){},close(){this.readyState=3;}}) };
}

function resolveQuery(p,index, capabilities = {}) {
  const s=p.state;
  assert(s.queries[index]?.sequence===String(s.sequence),"query must use actual displayed frame sequence");
  s.queries[index].resolve({
    Geometry:{Generation:String(s.geometry),Revision:"1",Size:{X:s.width,Y:s.height}},
    Capabilities:{MaxTouches:2,TouchPressure:true,Pen:true,PenPressure:true,PenTilt:true,PenHover:true,...capabilities},
  });
}

async function open(canvas,p,options={}) {
  const viewer=new DesktopViewer({canvas});
  await viewer.start({api:p.api,protocol:"native",allowTrustedNone:true,enableInput:true,socketFactory:p.socketFactory,...options});
  await until(()=>viewer.getStats().sequence===1,"initial render");
  viewer.setInputEnabled(true);
  canvas.focus();
  return viewer;
}

function pointer(canvas,type,id,action,x,y,buttons=0,extra={}) {
  const r=canvas.getBoundingClientRect();
  canvas.dispatchEvent(new PointerEvent(action==="lostpointercapture"?action:"pointer"+action,{
    pointerType:type,pointerId:id,isPrimary:id!==101,clientX:r.left+x,clientY:r.top+y,
    buttons,button:buttons?0:-1,pressure:buttons?0.5:0,bubbles:true,cancelable:true,...extra,
  }));
}
function key(canvas,down) {
  canvas.dispatchEvent(new KeyboardEvent(down?"keydown":"keyup",{key:"a",code:"KeyA",bubbles:true,cancelable:true}));
}

export async function runDigitizerViewerFixture(canvas) {
  const p=peer(), s=p.state;
  const viewer=await open(canvas,p);
  try {
    assert(viewer.state.nativeTouch&&viewer.state.nativePen&&viewer.state.digitizerMode==="native","native negotiation not exposed");
    assert(canvas.style.touchAction==="none","native canvas may lose touch to browser");
    const event=(id,action,x,y,buttons=1)=>pointer(canvas,"touch",id,action,x,y,buttons);
    event(100,"down",10,15);
    key(canvas,true); // must remain after the unresolved first touch
    event(101,"down",40,35);
    event(100,"move",12,16);
    event(101,"move",43,37);
    await until(()=>s.queries.length===1,"shared initial geometry query");
    assert(s.events.length===0,"input bypassed pending geometry");
    resolveQuery(p,0);
    await until(()=>s.events.length===5,"ordered digitizer phases");
    assert(s.events.map(v=>v.kind).join(",")==="touch,key,touch,touch,touch","mixed input order changed");
    const a=s.events[0].ID,b=s.events[2].ID;
    assert(a!==b&&s.active.size===2&&s.active.get(a).X===12&&s.active.get(b).X===43,"two independent contacts not active");
    assert(!s.events[0].HasPressure,"generic touch pressure was fabricated");
    event(100,"up",12,16,0);
    assert(s.active.size===1&&s.active.has(b),"lifting one touch released the other");
    s.blockCancel=true;
    // Browsers may dispatch lost capture with only the pointer ID.
    pointer(canvas,"",101,"lostpointercapture",43,37,0);
    await until(()=>s.active.size===0,"queued cancellation retry");
    assert(s.attempts===1&&s.events.filter(v=>v.kind==="touch"&&v.Phase===4).length===1,"contact cancellation replayed");

    // Real pen phase model, hover is independent of contact.
    pointer(canvas,"pen",200,"move",20,20,0,{tiltX:12,tiltY:-7});
    pointer(canvas,"pen",200,"down",20,20,1,{pressure:0.5,tiltX:12,tiltY:-7});
    pointer(canvas,"pen",200,"move",23,24,1,{pressure:0.75,tiltX:24,tiltY:-15});
    pointer(canvas,"pen",200,"up",23,24,0);
    pointer(canvas,"pen",200,"leave",23,24,0);
    await until(()=>s.queries.length===2,"pen geometry query");
    resolveQuery(p,1);
    await until(()=>s.events.filter(v=>v.kind==="pen").length===5,"pen phases");
    const pen=s.events.filter(v=>v.kind==="pen");
    assert(pen.map(v=>v.Phase).join(",")==="5,1,2,3,6"&&!s.pen,"pen lifecycle mismatch");
    assert(pen[2].HasPressure&&pen[2].Pressure===49151&&pen[2].HasTilt&&pen[2].TiltX===24&&pen[2].TiltY===-15,"pen metadata missing");

    // Focus loss while geometry request is pending must not dispatch late.
    event(300,"down",5,8);
    await until(()=>s.queries.length===3,"pending blur query");
    const before=s.events.filter(v=>v.kind==="touch").length;
    canvas.dispatchEvent(new Event("blur"));
    resolveQuery(p,2);
    await sleep(35);
    assert(s.events.filter(v=>v.kind==="touch").length===before&&!s.active.size,"pending Down replayed after blur");

    canvas.focus();
    event(301,"down",8,9);
    await until(()=>s.queries.length===4,"active blur query");resolveQuery(p,3);
    await until(()=>s.active.size===1,"active touch");
    event(301,"cancel",8,9,0);
    await until(()=>s.active.size===0,"pointercancel released contact");
    event(304,"down",12,14);
    await until(()=>s.queries.length===5,"window blur gesture");resolveQuery(p,4);
    await until(()=>s.active.size===1,"contact before window blur");
    window.dispatchEvent(new Event("blur"));
    await until(()=>s.active.size===0,"window blur released accepted contact");

    // Resolution change clears old gesture, and next gesture asks for new
    // displayed frame sequence and uses its new token.
    canvas.focus();event(302,"down",10,11);
    await until(()=>s.queries.length===6,"resize gesture query");resolveQuery(p,5);
    await until(()=>s.active.size===1,"pre-resize touch");
    s.sequence=2;s.width=80;s.height=60;s.geometry=2;
    s.changed();
    await until(()=>viewer.getStats().sequence===2&&s.active.size===0,"resize ended old contact");
    assert(s.events.at(-1).geometry==="1"&&s.events.at(-1).Phase===4,"resize remapped old contact");
    event(303,"down",10,11);
    await until(()=>s.queries.length===7,"new geometry query");resolveQuery(p,6);
    await until(()=>s.active.size===1,"new generation touch");
    assert(s.events.at(-1).geometry==="2","new touch reused stale mapping");
    viewer.stop();
    assert(s.closed&&s.active.size===0&&s.events.at(-1).Phase===4,"stop failed to end admitted contact");
    assert(canvas.style.touchAction!=="none","touch action not restored");
  } finally { viewer.destroy(); }

  // Native unsupported must not become mouse unless explicitly requested.
  const no=peer(0), unsupported=await open(canvas,no);
  let unsupportedMessages=0;
  unsupported.addEventListener("operationerror",()=>unsupportedMessages++);
  try {
    pointer(canvas,"touch",100,"down",10,10,1);
    pointer(canvas,"touch",100,"up",10,10,0);
    pointer(canvas,"pen",200,"down",10,10,1);
    await sleep(25);
    assert(unsupportedMessages===2&&!no.state.events.length&&!no.state.queries.length,"unsupported digitizer silently fell back");
  } finally {unsupported.destroy();}
  const mouse=peer(0), compatibility=await open(canvas,mouse,{digitizerMode:"mouse"});
  try{
    pointer(canvas,"touch",100,"down",10,10,1);
    pointer(canvas,"touch",100,"up",10,10,0);
    assert(mouse.state.events.length===2&&mouse.state.events.every(v=>v.kind==="mouse"),"explicit mouse compatibility failed");
  } finally {compatibility.destroy();}

  // Pen contact-only backends may still accept the down/up pair even when
  // the browser supplied optional hover events first.
  const penOnly=peer(penFlag), contact=await open(canvas,penOnly);
  try {
    pointer(canvas,"pen",201,"move",20,20,0);
    pointer(canvas,"pen",201,"down",20,20,1);
    pointer(canvas,"pen",201,"up",20,20,0);
    await until(()=>penOnly.state.queries.length===1,"contact-only mapping");
    resolveQuery(penOnly,0,{MaxTouches:0,PenHover:false});
    await until(()=>penOnly.state.events.length===2,"contact-only phases");
    assert(penOnly.state.events.map(v=>v.Phase).join(",")==="1,3","unsupported hover discarded pen contact");
  } finally {contact.destroy();}
  // Malformed/stale geometry and ambiguous asynchronous failures cannot
  // cause a replay to the remote contact sink.
  const stale=peer(), guarded=await open(canvas,stale);
  try {
    let failures=0;
    guarded.addEventListener("operationerror",()=>failures++);
    pointer(canvas,"touch",400,"down",10,10,1);
    await until(()=>stale.state.queries.length===1,"stale mapping query");
    stale.state.queries[0].resolve({Geometry:{Generation:"1",Revision:"0",Size:{X:999,Y:999}},Capabilities:{MaxTouches:2,Pen:true}});
    await until(()=>failures===1,"stale geometry refused");
    assert(!stale.state.events.length,"stale mapping dispatched input");
    pointer(canvas,"touch",401,"down",10,10,1);
    await until(()=>stale.state.queries.length===2,"fresh mapping query");resolveQuery(stale,1);
    await until(()=>stale.state.active.size===1,"admitted contact");
    stale.state.errors.push({code:"input-rejected",message:"simulated remote refusal"}); stale.state.changed();
    await until(()=>guarded.state.phase==="error"&&stale.state.closed,"uncertain input did not close");
    assert(stale.state.events.filter(v=>v.kind==="touch"&&v.Phase===1).length===1&&!stale.state.active.size,"remote failure replayed or left touch");
  } finally {guarded.destroy();}
  return {twoContacts:true,independentLift:true,cancelRetry:true,penMetadata:true,blurCancellation:true,resizeMapping:true,stopReset:true,unsupportedNoFallback:true,explicitMouseCompatibility:true,contactOnlyPen:true,staleRejected:true,asyncFailureClosed:true};
}
