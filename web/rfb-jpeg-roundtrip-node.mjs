import {readFile} from 'node:fs/promises';
import {pathToFileURL} from 'node:url';
import {resolve} from 'node:path';
import assert from 'node:assert/strict';
await import(pathToFileURL(resolve(process.argv[3])).href);
const go=new Go(),{instance}=await WebAssembly.instantiate(await readFile(process.argv[2]),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
const a=globalThis.GoDesktop,w=384,h=256;
const server=a.createServerWithOptions(65536,w*h,w,h,true,{allowJPEG:true});
const client=a.createClientWithOptions(65536,w*h,true,{jpegQuality:50});
assert(server&&client);
const initial=new Uint8Array(w*h*4);
for(let i=0;i<initial.length;i+=4){initial[i]=25;initial[i+1]=30;initial[i+2]=35;initial[i+3]=255;}
const changed=initial.slice();
for(let y=0;y<h;y++)for(let x=128;x<w;x++){
 const i=(y*w+x)*4;
 changed[i]=(3*x+y)%256;changed[i+1]=(x+2*y)%256;changed[i+2]=(x^y)%256;
}
for(let y=8;y<20;y++)for(let x=8;x<20;x++){changed[(y*w+x)*4+2]=210;}
function link(from,to){let pending=new Uint8Array();const out=new Uint8Array(4096);return ()=>{if(!pending.length){const n=a.drain(from,out);assert(n>=0);pending=out.slice(0,n);}if(pending.length){const n=a.feed(to,pending);assert(n>=0);pending=pending.subarray(n);}};}
const ab=link(server,client),ba=link(client,server);
async function until(fn){const deadline=Date.now()+12000;for(let i=0;!fn();i++){ab();ba();if(i%8===0)await new Promise(r=>setTimeout(r,0));assert(Date.now()<deadline,a.status(client)?.error||'timeout');}}
const out=new Uint8Array(initial.length);
function snapshot(){const s=a.copyFrameSnapshot(client,out);assert.equal(s.bytes,out.length);return Buffer.from(out);}
try{
 assert.equal(a.publishFrame(server,initial,w,h),0);
 await until(()=>a.frameInfo(client).sequence>0);
 assert.deepEqual(snapshot(),Buffer.from(initial));
 const prior=a.frameInfo(client).sequence;
 assert.equal(a.publishFrame(server,changed,w,h),0);
 await until(()=>a.frameInfo(client).sequence>prior);
 const lossy=snapshot();
 assert.notDeepEqual(lossy,Buffer.from(changed));
 for(let y=0;y<h;y++)assert.deepEqual(lossy.subarray(y*w*4,(y*w+120)*4),Buffer.from(changed.subarray(y*w*4,(y*w+120)*4)));
 let exact=false;
 await until(()=>{const f=a.frameInfo(client);if(f.sequence<=prior+1)return false;exact=snapshot().equals(Buffer.from(changed));return exact;});
 assert(exact);
 console.log('PASS actual JS/WASM RFB negotiated Tight JPEG, exact small UI, exact idle repair');
}finally{a.close(client);a.close(server);}
process.exit(0);
