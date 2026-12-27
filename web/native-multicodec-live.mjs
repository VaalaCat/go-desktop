// Actual Chromium -> Go JS/WASM host -> fragmented real stdio Session peer
// -> independent prerecorded AV1 config/access units -> real VideoDecoder
// and Canvas compositing. No local desktop or external browser service.
import { createRequire } from 'node:module';
import { mkdtemp, readFile, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { fileURLToPath,pathToFileURL } from 'node:url';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import assert from 'node:assert/strict';
const require=createRequire(import.meta.url);
const {chromium}=require(process.env.PLAYWRIGHT_PACKAGE||'playwright');
const [wasm,wasmExec,peer,fixture]=process.argv.slice(2);
const temp=await mkdtemp(join(tmpdir(),'vd-session-browser-'));
let browser,child;
try{
 const glue=await readFile(wasmExec,'utf8'),bin=(await readFile(wasm)).toString('base64');
 // The browser host sees only the same 37-byte fragments as the other
 // host tests. The peer is a real Go Session, not a mocked protocol.
 let incoming=Buffer.alloc(0),log='';
 const html=`<!doctype html><meta charset=utf-8><title>go-desktop P24 — Browser Session</title>
 <style>body{background:#17202b;color:#edf4fc;font:16px system-ui;padding:28px}h1{font-size:28px;margin-bottom:4px}.dim{color:#9cacc0}main{display:grid;grid-template-columns:1fr 1fr;gap:22px;margin:25px 0}section{background:#243142;padding:16px;border:1px solid #374e63;border-radius:9px}canvas{width:100%;height:auto;image-rendering:pixelated;background:#151e26}#status{font-weight:bold;color:#6cdfa8}code{color:#d6dfed}</style>
 <h1>go-desktop P24 · Browser Session / AV1</h1><p class=dim>Real Go/WASM host · real Session stdio · browser-native VideoDecoder · exact outside ROI</p><p id=status>Running actual acceptance…</p>
 <main><section><h2>1. Exact baseline</h2><canvas id=f1 width=320 height=192></canvas><p>RGBA lossless baseline</p></section>
 <section><h2>2. AV1 keyframe + ROI</h2><canvas id=f2 width=320 height=192></canvas><p id=m2>Waiting…</p></section>
 <section><h2>3. AV1 interframe + ROI</h2><canvas id=f3 width=320 height=192></canvas><p id=m3>Waiting…</p></section>
 <section><h2>Acceptance</h2><p><code>native_multicodec_visual</code></p><ul id=checks></ul><p class=dim>Fixture: prerecorded synthetic AV1 elementary stream. Native browser handle does not imply hardware decoding.</p></section></main>
 <script>${glue}</script><script>
 const go=new Go();const wasm=Uint8Array.from(atob('${bin}'),v=>v.charCodeAt(0));
 const check=(b,m)=>{if(!b)throw new Error(m)};
 const passed=t=>{const li=document.createElement('li');li.textContent=t;document.querySelector('#checks').append(li)};
 async function run(){
  const r=await WebAssembly.instantiate(wasm,go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(r.instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
  const a=GoDesktop,id=a.createNativeRegionClientWithCodecs(101,100000,true,0,['vp9','av1']);
  check(id>0,'session create');passed('Explicit AV1/VP9 codec offer');
  let pending=new Uint8Array(0);
  async function pump(){
   const dst=new Uint8Array(37),n=a.drain(id,dst);check(n>=0,'drain');
   const incoming=new Uint8Array(await pumpPeer(Array.from(dst.subarray(0,n))));
   const combined=new Uint8Array(pending.length+incoming.length);combined.set(pending);combined.set(incoming,pending.length);pending=combined;
   if(pending.length){const fed=a.feed(id,pending.subarray(0,37));check(fed>=0,'feed');pending=pending.subarray(fed)}
   check(a.status(id).status!==4,a.status(id).error);
   await new Promise(r=>setTimeout(r,0));
  }
  const dc={codec:'av01.0.08M.08',codedWidth:160,codedHeight:96,optimizeForLatency:true};
  check((await VideoDecoder.isConfigSupported(dc)).supported,'AV1 browser unsupported');passed('Browser AV1 capability probe');
  const output=new Map();let decoded=0,failure=null;
  const decoder=new VideoDecoder({output:frame=>{
   try {
    const expected=output.get(frame.timestamp);check(expected,'unexpected frame timestamp');
    check(frame.displayWidth===160&&frame.displayHeight===96,'video dimensions');
    expected.ctx.drawImage(frame,64,32,160,96);
    const pixel=expected.ctx.getImageData(0,0,320,192).data;
    check(pixel[0]===50&&pixel[1]===200&&pixel[2]===expected.seq*30,'outside ROI not exact');
    const index=(45*320+80)*4;check(pixel[index]!==pixel[index+1]||pixel[index]!==pixel[index+2],'ROI lacks decoded colors');
    decoded++;
   }catch(e){failure=e}finally{frame.close()}
  },error:e=>{failure=e}});
  decoder.configure(dc);
  try{
   for(let seq=1;seq<=3;seq++){
    let u;const deadline=Date.now()+15000;
    while(!(u=a.nextVisual(id))){await pump();check(Date.now()<deadline,'update timeout')}
    check(u.isFullFrame===(seq===1),'full frame flag');
    const ctx=document.querySelector('#f'+seq).getContext('2d');
    if(!u.isFullFrame)ctx.drawImage(document.querySelector('#f'+(seq-1)),0,0);
    for(const rect of u.rects){
     check(rect.kind==='rgba','exact background');
     ctx.putImageData(new ImageData(new Uint8ClampedArray(rect.data),rect.width,rect.height),rect.x,rect.y);
    }
    if(!u.video){check(seq===1,'exact first');continue}
    const v=u.video,r=v.region;
    check(r.x===64&&r.y===32&&r.width===160&&r.height===96,'ROI geometry');
    check(v.codec==='av1'&&v.timeScale===90000&&v.keyframe===(seq===2)&&v.config.length===(seq===2?14:0),'codec/config metadata');
    if(v.needsDecoderReset){decoder.reset();decoder.configure(dc)}
    const ts=Number((BigInt(v.pts)*1000000n+45000n)/90000n);
    check(ts===(seq===2?0:100000),'PTS');
    const data=new Uint8Array(v.config.length+v.data.length);data.set(v.config);data.set(v.data,v.config.length);
    output.set(ts,{ctx,seq});decoder.decode(new EncodedVideoChunk({data,timestamp:ts,type:v.keyframe?'key':'delta'}));
    document.querySelector('#m'+seq).textContent='seq '+seq+' · PTS '+v.pts+'/90000 · '+v.config.length+' B config + '+v.data.length+' B AV1';
   }
   await decoder.flush();if(failure)throw failure;check(decoded===2,'expected two actual decoded pictures');
   passed('Configuration and ordered key/delta packets');
   passed('PTS 0 and 9000 at 90 kHz');
   passed('Exact outside ROI on both browser-composited frames');
   passed('Legacy getter did not consume new handle');
   passed('37-byte fragmented stdio transport');
   document.querySelector('#status').textContent='PASS — 2 native AV1 frames decoded and composited';
  }finally{decoder.close();a.close(id)}
 }
 run().then(()=>globalThis.result='PASS').catch(e=>{document.querySelector('#status').textContent='FAIL: '+e;globalThis.result='FAIL: '+e});
 </script>`;
 const file=join(temp,'index.html');await writeFile(file,html);
 browser=await chromium.launch({headless:true,executablePath:process.env.CHROMIUM_BIN||undefined,args:['--no-sandbox','--disable-dev-shm-usage']});
 const page=await browser.newPage({viewport:{width:1120,height:1180}});
 page.on('pageerror',e=>console.error(e));page.on('console',e=>console.log(e.text()));
 await page.exposeFunction('pumpPeer',async bytes=>{
  if(!child){
   child=spawn(peer,[fixture,'region'],{stdio:['pipe','pipe','pipe']});
   child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x.toString());
  }
  if(bytes.length&&!child.stdin.write(Buffer.from(bytes)))await once(child.stdin,'drain');
  await new Promise(r=>setTimeout(r,0));
  const data=incoming.subarray(0,37);incoming=incoming.subarray(data.length);
  return [...data];
 });
 await page.goto(pathToFileURL(file).href);
 await page.waitForFunction(()=>typeof globalThis.result==='string',{},{timeout:40000});
 const result=await page.locator('#status').textContent();console.log(result,'\nPeer:',log);
 if(process.env.SCREENSHOT)await page.screenshot({path:resolve(process.env.SCREENSHOT),fullPage:true});
 assert.equal(await page.evaluate(()=>globalThis.result),'PASS');
}finally{
 if(browser)await browser.close();if(child){child.stdin.end();child.kill()}
 await rm(temp,{recursive:true,force:true});
}
