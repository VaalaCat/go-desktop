import {readFile} from 'node:fs/promises';
import {pathToFileURL} from 'node:url';
import {resolve} from 'node:path';
import assert from 'node:assert/strict';
const [wasm,wasmExec]=process.argv.slice(2);
await import(pathToFileURL(resolve(wasmExec)).href);
const go=new Go(),{instance}=await WebAssembly.instantiate(await readFile(wasm),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
const a=GoDesktop,w=480,h=320,cap=65536,q=262144,flags=8|4;
const server=a.createNativeLaneServer(4096,w*h,w,h,true,flags,cap,q);
const client=a.createNativeLaneClient(4096,w*h,true,flags,2,[],0,0,cap,q,8,262144);
assert(server&&client);
const pending=new Map(),scratch=new Uint8Array(4096),packet=new Uint8Array(q);
let previewBytes=0;
function stream(from,to,lane){
 const key=from+':'+lane;let p=pending.get(key)||new Uint8Array();
 if(!p.length){const n=a.drainNativeLane(from,lane,scratch);assert(n>=0);p=scratch.slice(0,n);}
 if(p.length){const n=a.feedNativeLane(to,lane,p);assert(n>=0&&n<=p.length);p=p.subarray(n);}
 pending.set(key,p);
}
function datagrams(){
 for(let i=0;i<256;i++){
  const n=a.drainNativeLane(server,2,packet);assert(n>=0);
  if(!n)break;
  previewBytes+=n;
  const got=a.feedNativeLane(client,2,packet.subarray(0,n));assert(got===0||got===n);
 }
}
async function pump(pictures=true){
 stream(client,server,0);stream(server,client,0);
 if(pictures){datagrams();stream(client,server,1);stream(server,client,1);}
 await new Promise(r=>setTimeout(r,0));
}
async function until(test,label,pictures=true){
 const deadline=Date.now()+15000;
 for(;;){const value=test();if(value)return value;
  assert.notEqual(a.status(client).status,4,a.status(client).error);
  assert(Date.now()<deadline,label);await pump(pictures);
 }
}
function noisy(seed){let n=seed>>>0;const p=new Uint8Array(w*h*4);for(let i=0;i<p.length;i+=4){n^=n<<13;n^=n>>>17;n^=n<<5;p[i]=n&255;p[i+1]=(n>>>8)&255;p[i+2]=(n>>>16)&255;p[i+3]=255;}return p;}
function mixed(){const p=noisy(1);for(let y=0;y<128;y++)for(let x=0;x<128;x++){const index=(y*w+x)*4;p.set(y%13<8&&x%11<3?[210,130,34,255]:[24,32,40,255],index)}return p}
function rgba(p){const o=p.slice();for(let i=0;i<p.length;i+=4){o[i]=p[i+2];o[i+2]=p[i];}return o;}
function push(p){assert.equal(a.publishFrame(server,p,w,h),0);}
try{
 const initial=await until(()=>a.nextVisual(client),'initial exact frame');
 assert(initial.isFullFrame);
 const capabilities=a.desktopCapabilities(client);
 assert.equal(Math.floor(capabilities/2**36)%2,1,'Picture lane not negotiated');
 assert.equal(Math.floor(capabilities/2**46)%2,1,'Preview lane not negotiated');
 push(mixed());
 // Stop forwarding picture bytes while preserving control traffic. More
 // than the single-stream 30 pending input credit must make progress.
 await until(()=>a.nativeLaneState(server,1).outputReady>0,'picture wait',false);
 const preview=await until(()=>{datagrams();const v=a.nextVisual(client);return v?.preview?.rects.length&&v},'independent preview while picture blocked',false);
 assert.equal(preview.sequence,initial.sequence);
 assert.equal(preview.isPreviewOnly,true);
 assert.equal(preview.rects.length,0);
 assert(preview.preview.rects.some(r=>r.kind==='png') && preview.preview.rects.some(r=>r.kind==='jpeg'));
 for(let i=0;i<96;i++){assert.equal(a.sendKey(client,100+(i>>1),!(i&1)),0);
  const event=await until(()=>a.nextInput(server),'control blocked',false);assert(event);}
 const next=await until(()=>{const v=a.nextVisual(client);return v?.rects.length&&v},'reliable replacement');
 assert(next.preview.clear.length);
 assert.equal(next.isPreviewOnly,false);
 assert(previewBytes>0);
 console.log('PASS Go JS/WASM separate control, mixed PNG/JPEG overlay before picture, and reliable overlay clear');
}finally{a.close(client);a.close(server);}
process.exit(0);
