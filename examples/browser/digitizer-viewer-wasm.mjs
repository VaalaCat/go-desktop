// Actual Chromium + built Go/WASM + Native Session over loopback WebSocket to
// an observable Go-owned digitizer fixture. No physical desktop injection.
// Build examples/browser/digitizerfixture first.
import {createRequire} from "node:module";
import {spawn} from "node:child_process";
import {once} from "node:events";
import {resolve} from "node:path";
const {chromium}=createRequire(import.meta.url)(process.env.PLAYWRIGHT_PACKAGE||"playwright");
const executable=process.env.GO_DESKTOP_DIGITIZER_FIXTURE;
if(!executable)throw Error("set GO_DESKTOP_DIGITIZER_FIXTURE to compiled fixture binary");
const peer=spawn(executable,["-web",resolve(process.argv[2]||"dist/quickstart/web")],{stdio:["ignore","pipe","inherit"]});
let address="";
const endpoint=await new Promise((ok,reject)=>{
  peer.once("error",reject);peer.once("exit",code=>reject(Error("fixture exited: "+code)));
  peer.stdout.on("data",b=>{address+=b;if(address.includes("\n"))ok(address.trim().split("\n")[0]);});
});
let browser;
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
const assert=(ok,msg)=>{if(!ok)throw Error(msg)};
const read=async()=>(await fetch(endpoint+"/state")).json();
async function until(check,msg){
  const deadline=performance.now()+10000;
  while(true){const s=await read();if(check(s))return s;if(performance.now()>deadline)throw Error("timeout: "+msg+" "+JSON.stringify(s));await sleep(10);}
}
try{
  browser=await chromium.launch({executablePath:process.env.CHROMIUM_BIN||undefined,headless:true,args:["--no-sandbox","--disable-dev-shm-usage"]});
  const page=await browser.newPage({viewport:{width:800,height:500}});
  await page.goto(endpoint);
  await page.evaluate(async()=>{
    const {DesktopViewer}=await import("/desktop-viewer.js");
    const canvas=document.getElementById("screen");
    const viewer=globalThis.fixtureViewer=new DesktopViewer({canvas});
    await viewer.start({protocol:"native",allowTrustedNone:true,enableInput:true,url:"/session"});
    const deadline=performance.now()+5000;
    while(!viewer.stats.sequence){if(performance.now()>deadline)throw Error("no initial frame");await new Promise(r=>setTimeout(r,5));}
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
  console.log("PASS real Chromium + Go WASM + Native Session WebSocket against owned observable Go fixture (not OS input).");
}finally{
  await browser?.close();
  if(peer.exitCode===null){peer.kill();await once(peer,"exit");}
}
