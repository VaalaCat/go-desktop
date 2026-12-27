// Actual Chromium + built Go/WASM + Native Session over loopback WebSocket to
// an observable Go-owned digitizer fixture. No physical desktop injection.
// Build web/digitizerfixture first.
import {createRequire} from "node:module";
import {spawn} from "node:child_process";
import {mkdtemp,readFile,rm,symlink,writeFile} from "node:fs/promises";
import {once} from "node:events";
import {join,resolve} from "node:path";
import {tmpdir} from "node:os";
const {chromium}=createRequire(import.meta.url)(process.env.PLAYWRIGHT_PACKAGE||"playwright");
const executable=process.env.GO_DESKTOP_DIGITIZER_FIXTURE;
if(!executable)throw Error("set GO_DESKTOP_DIGITIZER_FIXTURE to compiled fixture binary");
const source=resolve(process.argv[2]||"dist/web");
const assets=await mkdtemp(join(tmpdir(),"go-desktop-digitizer-"));
for(const file of ["desktop-viewer.js","input.js","wasm_exec.js","go-desktop-browser.wasm"])await symlink(join(source,file),join(assets,file));
const assert=(ok,msg)=>{if(!ok)throw Error(msg)};
  const workerSource=await readFile(new URL("./desktop-worker.js",import.meta.url),"utf8");
  const instrumented=workerSource
    .replace("function pump(run) {", "function pump(run) { postMessage({kind:'test-pump'});")
    .replace("api.onChange(run.handle, () => schedule(run));", "api.onChange(run.handle, () => {postMessage({kind:'test-change'});schedule(run);});")
    .replace("self.onmessage = ({ data: event }) => {", "self.onmessage = ({ data: event }) => { if (event.testInputAt !== undefined) testInputAt = event.testInputAt;");
  assert(instrumented.includes("test-pump")&&instrumented.includes("test-change")&&instrumented.includes("event.testInputAt"),"benchmark instrumentation missing");
  await writeFile(join(assets,"desktop-worker.js"), `
    let testInputAt;
    const Socket=WebSocket;
    globalThis.WebSocket=class extends Socket {
      send(data) {
        super.send(data);
        if (testInputAt !== undefined) {
          postMessage({kind:'test-sent', latency:performance.timeOrigin+performance.now()-testInputAt});
          testInputAt=undefined;
        }
      }
    };
    ${instrumented}
  `);
const peer=spawn(executable,["-web",assets],{stdio:["ignore","pipe","inherit"]});
let address="";
const endpoint=await new Promise((ok,reject)=>{
  peer.once("error",reject);peer.once("exit",code=>reject(Error("fixture exited: "+code)));
  peer.stdout.on("data",b=>{address+=b;if(address.includes("\n"))ok(address.trim().split("\n")[0]);});
});
let browser;
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
const read=async()=>(await fetch(endpoint+"/state")).json();
async function until(check,msg){
  const deadline=performance.now()+10000;
  while(true){const s=await read();if(check(s))return s;if(performance.now()>deadline)throw Error("timeout: "+msg+" "+JSON.stringify(s));await sleep(10);}
}
try{
  browser=await chromium.launch({executablePath:process.env.CHROMIUM_BIN||undefined,headless:true,args:["--no-sandbox","--disable-dev-shm-usage"]});
  const page=await browser.newPage({viewport:{width:800,height:500}});
  await page.addInitScript(()=>{
    const WorkerType=Worker;
    globalThis.Worker=class extends WorkerType {
      constructor(url,options){
        super(url,options);
        globalThis.benchmarkWorker=this;
        globalThis.benchmark={pumps:0,changes:0,latencies:[]};
        this.addEventListener("message",({data})=>{
          if(data.kind==="test-pump")benchmark.pumps++;
          if(data.kind==="test-change")benchmark.changes++;
          if(data.kind==="test-sent")benchmark.latencies.push(data.latency);
        });
      }
      postMessage(data,...args){
        if(data.method==="sendKey"&&globalThis.testInputAt!==undefined) data.testInputAt=globalThis.testInputAt;
        return super.postMessage(data,...args);
      }
    };
  });
  await page.goto(endpoint);
  await page.evaluate(async()=>{
    const {DesktopViewer}=await import("/desktop-viewer.js");
    const canvas=document.getElementById("screen");
    const viewer=globalThis.fixtureViewer=new DesktopViewer({canvas});
    await viewer.start({worker:false,protocol:"native",allowTrustedNone:true,enableInput:true,url:"/session"});
    const deadline=performance.now()+5000;
    while(!viewer.getStats().sequence){if(performance.now()>deadline)throw Error("no initial frame");await new Promise(r=>setTimeout(r,5));}
    if(!viewer.state.nativeTouch||!viewer.state.nativePen)throw Error("WASM native digitizer not negotiated");
    viewer.setInputEnabled(true);canvas.focus();
    globalThis.fixturePointer=(type,id,action,x,y,buttons=0,extra={})=>{
      const r=canvas.getBoundingClientRect();
      canvas.dispatchEvent(new PointerEvent("pointer"+action,{pointerType:type,pointerId:id,isPrimary:id!==101,clientX:r.left+x*2,clientY:r.top+y*2,
        button:buttons?0:-1,buttons,pressure:buttons?.5:0,bubbles:true,cancelable:true,...extra}));
    };
  });
  const pointer=(...args)=>page.evaluate(v=>fixturePointer(...v),args);
  await pointer("touch",100,"down",40,60,1);
  await pointer("touch",101,"down",220,100,1);
  await pointer("touch",100,"move",70,65,1);
  await pointer("touch",101,"move",240,115,1);
  let state=await until(s=>Object.values(s.Touches).some(p=>p.X===70&&p.Y===65)&&Object.values(s.Touches).some(p=>p.X===240&&p.Y===115),"two moved contacts");
  assert(Object.keys(state.Touches).length===2,"missing simultaneous contact");
  if(process.env.SCREENSHOT){
    await page.waitForFunction(()=>{
      const c=document.getElementById("screen"),ctx=c.getContext("2d");
      const a=ctx.getImageData(70,65,1,1).data,b=ctx.getImageData(240,115,1,1).data;
      return (a[1]===210&&b[1]===170)||(a[1]===170&&b[1]===210);
    });
    await page.locator("#screen").screenshot({path:resolve(process.env.SCREENSHOT)});
  }
  await pointer("touch",100,"up",70,65,0);
  state=await until(s=>Object.keys(s.Touches).length===1,"one touch remains");
  assert(Object.values(state.Touches)[0].X===240,"wrong remaining contact");
  await pointer("touch",101,"cancel",240,115,0);
  await until(s=>Object.keys(s.Touches).length===0,"pointer cancel");
  await pointer("pen",202,"move",90,120,0,{tiltX:12,tiltY:-15});
  await pointer("pen",202,"down",90,120,1,{pressure:.5,tiltX:12,tiltY:-15});
  await pointer("pen",202,"move",100,130,1,{pressure:.75,tiltX:20,tiltY:-30});
  await pointer("pen",202,"up",100,130,0);
  await pointer("pen",202,"leave",100,130,0);
  state=await until(s=>s.Events.filter(v=>v.Kind==="pen").length===5 && s.Pen===null,"pen lifecycle");
  const pen=state.Events.filter(v=>v.Kind==="pen");
  assert(pen.map(v=>v.Phase).join(",")==="5,1,2,3,6","pen phases");
  assert(pen[2].HasPressure&&pen[2].Pressure===49151&&pen[2].HasTilt&&pen[2].TiltX===20&&pen[2].TiltY===-30,"pen metadata");
  await pointer("touch",300,"down",30,40,1);
  await until(s=>Object.keys(s.Touches).length===1,"touch before disconnect");
  await page.evaluate(()=>fixtureViewer.stop());
  state=await until(s=>s.Resets>0&&Object.keys(s.Touches).length===0,"disconnect reset");
  console.log(JSON.stringify({touchEvents:state.Events.filter(v=>v.Kind==="touch").length,penEvents:pen.length,controllerResets:state.Resets,twoIndependentContacts:true,penMetadata:true}));
  const metrics=await page.evaluate(async()=>{
    const {DesktopViewer}=await import("/desktop-viewer.js");
    const canvas=document.createElement("canvas");document.body.append(canvas);
    const viewer=new DesktopViewer({canvas,bindPointer:false});
    await viewer.start({protocol:"native",codecs:"none",allowTrustedNone:true,enableInput:true,url:"/session"});
    if(!viewer.getStats().frames)await new Promise(resolve=>viewer.addEventListener("frame",resolve,{once:true}));
    await new Promise(resolve=>setTimeout(resolve,500));
    const {pumps,changes}=benchmark, seq=viewer.getStats().sequence;
    const started=performance.now();
    await new Promise(resolve=>setTimeout(resolve,10000));
    const idleMs=performance.now()-started;
    const idlePumps=benchmark.pumps-pumps, idleChanges=benchmark.changes-changes;
    if(seq!==viewer.getStats().sequence || idlePumps || idleChanges)throw Error(JSON.stringify({idleMs,idlePumps,idleChanges,seq,endSeq:viewer.getStats().sequence}));
    viewer.setInputEnabled(true);
    for(let i=0;i<128;i++){
      const sent=new Promise((resolve,reject)=>{
        const timeout=setTimeout(()=>{benchmarkWorker.removeEventListener("message",receive);reject(Error("No byte emitted for input "+i));},2000);
        function receive({data}){if(data.kind==="test-sent"){clearTimeout(timeout);benchmarkWorker.removeEventListener("message",receive);resolve();}}
        benchmarkWorker.addEventListener("message",receive);
      });
      globalThis.testInputAt=performance.timeOrigin+performance.now();
      if(!viewer.sendKey("a",i%2===0))throw Error("Input not accepted");
      globalThis.testInputAt=undefined;
      await sent;
    }
    const sorted=benchmark.latencies.toSorted((a,b)=>a-b);
    viewer.destroy();
    return {idleMs,idlePumps,idleChanges,samples:sorted.length,meanMs:sorted.reduce((a,b)=>a+b,0)/sorted.length,p95Ms:sorted[Math.ceil(sorted.length*.95)-1]};
  });
  console.log("Worker + WASM + WebSocket:",JSON.stringify(metrics));
  assert(metrics.samples===128&&metrics.meanMs<2,"Average input-to-transport latency must be < 2 ms");
  console.log("PASS real Chromium + Go WASM + Native Session WebSocket against owned observable Go fixture (not OS input).");
}finally{
  await browser?.close();
  if(peer.exitCode===null){peer.kill();await once(peer,"exit");}
  await rm(assets,{recursive:true,force:true});
}
