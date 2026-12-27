import {readFile} from 'node:fs/promises';
import {pathToFileURL} from 'node:url';
import {resolve} from 'node:path';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
import {width,height,roi,verifyBackground} from '../examples/wasi/region-fixture-check.mjs';
const [wasm,wasmExec,peer,fixture]=process.argv.slice(2);
await import(pathToFileURL(resolve(wasmExec)).href);
const go=new Go(),{instance}=await WebAssembly.instantiate(await readFile(wasm),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
const a=globalThis.GoDesktop;
const id=a.createNativeRegionClient(101,500000,true,0);assert(id);
const child=spawn(peer,[fixture],{stdio:['pipe','pipe','pipe']});let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x);
const buf=new Uint8Array(37);
async function pump(){let n=a.drain(id,buf);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(buf.subarray(0,n))))await once(child.stdin,'drain');if(incoming.length){let k=Math.min(incoming.length,37);n=a.feed(id,new Uint8Array(incoming.subarray(0,k)));assert(n>=0&&n<=k);incoming=incoming.subarray(n)}await new Promise(r=>setTimeout(r,0))}
async function next(){const start=Date.now();for(;;){const v=a.nextVisual(id);if(v)return v;await pump();assert(Date.now()-start<20000,log)}}
const packets=[];
try{
 const bgra=Buffer.alloc(width*height*4);
 for(const [seq,full,decoderReset] of [[1,true],[2,false,true],[3,false,false],[3,true]]){
  const v=await next();assert.equal(v.isFullFrame,full);assert.equal(v.width,width);assert.equal(v.height,height);
  if(full){assert.equal(v.rects.length,1);assert.equal(v.video,undefined);}
  for(const rect of v.rects){
   assert.equal(rect.kind,'rgba');
   for(let y=0;y<rect.height;y++)for(let x=0;x<rect.width;x++){
    const src=(y*rect.width+x)*4,dst=((rect.y+y)*width+rect.x+x)*4;
    bgra.set([rect.data[src+2],rect.data[src+1],rect.data[src],rect.data[src+3]],dst);
   }
  }
  verifyBackground(bgra,seq,!full);
  if(!full){assert.equal(v.video.needsDecoderReset,decoderReset);assert.deepEqual(v.video.region,roi);packets.push(Buffer.from(v.video.data));}
 }
 assert.deepEqual(Buffer.concat(packets),await readFile(fixture));console.log('PASS browser WASM ROI: real H264 packet bytes + pixel-exact outside + same-seq repair, 37-byte fragmentation');
}finally{
 const exited=once(child,"close");child.stdin.end();child.kill();
 a.endInput(id);a.close(id);
 await exited;
}
