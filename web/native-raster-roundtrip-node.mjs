import {readFile} from 'node:fs/promises';
import {pathToFileURL} from 'node:url';
import {resolve} from 'node:path';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
const [wasm,wasmExec,peer]=process.argv.slice(2);
await import(pathToFileURL(resolve(wasmExec)).href);
const go=new Go(),{instance}=await WebAssembly.instantiate(await readFile(wasm),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
const a=globalThis.GoDesktop;
const id=a.createNativeHybridClient(65536,384*256,true,8|4);assert(id);
const child=spawn(peer,[],{stdio:['pipe','pipe','pipe']});
let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));
child.stderr.on('data',x=>log+=x.toString());
async function pump(){
 const buf=new Uint8Array(4096),n=a.drain(id,buf);assert(n>=0);
 if(n&&!child.stdin.write(Buffer.from(buf.slice(0,n))))await once(child.stdin,'drain');
 if(incoming.length){const count=Math.min(4096,incoming.length),m=a.feed(id,new Uint8Array(incoming.subarray(0,count)));assert(m>=0&&m<=count);incoming=incoming.subarray(m);}
 await new Promise(r=>setTimeout(r,0));
}
async function next(){
 const deadline=Date.now()+20000;
 for(;;){const u=a.nextVisual(id);if(u)return u;assert.notEqual(a.status(id).status,4,a.status(id).error);assert(Date.now()<deadline,log);await pump();}
}
try{
 const initial=await next();assert(initial.isFullFrame);assert.equal(initial.rects[0].kind,'rgba');
 assert(initial.deliveryID>0); assert.equal(a.reportNativePresentation(id,initial.deliveryID,2),0); assert.equal(a.reportNativePresentation(id,initial.deliveryID,3),0);
 assert.equal(a.reportNativePresentation(id,initial.deliveryID,1),-1);
 let found=false,step=0;
 while(step<5&&!found){
  step++;assert.equal(a.sendKey(id,96+step,true),0);assert.equal(a.sendKey(id,96+step,false),0);
  const u=await next();assert.equal(u.width,384);assert.equal(u.height,256);
  assert(u.deliveryID>initial.deliveryID);assert.equal(a.reportNativePresentation(id,u.deliveryID,2),0);
  const png=u.rects.find(r=>r.kind==='png'),jpeg=u.rects.find(r=>r.kind==='jpeg');
  if(png&&jpeg){
   assert.deepEqual([...png.data.subarray(0,8)],[137,80,78,71,13,10,26,10]);
   assert.deepEqual([...jpeg.data.subarray(0,2)],[255,216]);
   assert(png.x<128);assert(jpeg.x>=64);
   found=true;
  }
 }
 assert(found,'no mixed PNG/JPEG visual');
 const repair=await next();assert(repair.isFullFrame);
 assert.equal(repair.rects.length,1);const rect=repair.rects[0];assert.equal(rect.kind,'rgba');
 assert.equal(rect.data.length,384*256*4);
 const i=(10*384+10)*4;
 assert.deepEqual([...rect.data.subarray(i,i+4)],[80+step*40,30,25,255]);
 console.log('PASS JS/WASM mixed raster PNG + JPEG and exact idle repair via owned Session stdio');
}finally{a.close(id);child.stdin.end();child.kill();}
process.exit(0);
