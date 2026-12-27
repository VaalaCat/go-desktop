import {readFile} from 'node:fs/promises';
import {pathToFileURL} from 'node:url';
import {resolve} from 'node:path';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
const [wasm,wasmExec,peer,fixture]=process.argv.slice(2);
await import(pathToFileURL(resolve(wasmExec)).href);
const go=new Go(),{instance}=await WebAssembly.instantiate(await readFile(wasm),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
const a=globalThis.GoDesktop;
const id=a.createNativeHybridClient(101,100000,true,0);assert(id);
const child=spawn(peer,[fixture],{stdio:['pipe','pipe','pipe']});let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x);
const buf=new Uint8Array(37);
async function pump(){let n=a.drain(id,buf);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(buf.subarray(0,n))))await once(child.stdin,'drain');if(incoming.length){let k=Math.min(incoming.length,37);n=a.feed(id,new Uint8Array(incoming.subarray(0,k)));assert(n>=0&&n<=k);incoming=incoming.subarray(n)}await new Promise(r=>setTimeout(r,0))}
async function next(){const start=Date.now();for(;;){const v=a.nextVisual(id);if(v)return v;await pump();assert(Date.now()-start<15000,log)}}
const packets=[];let ok=false;
try{
 for(const [i,full,decoderReset] of [[0,true],[1,false,true],[2,false,false],[3,true]]){
  const v=await next();assert.equal(v.isFullFrame,full);assert.equal(v.width,320);assert.equal(v.height,180);
  if(full){
   assert.equal(v.video,undefined);assert.equal(v.rects.length,1);
   const {x,y,width,height,kind,data}=v.rects[0];
   assert.deepEqual([x,y,width,height,kind],[0,0,320,180,'rgba']);
   const want=i===0?[60,40,20,255]:[175,35,110,255];
   for(let j=0;j<data.length;j+=4)assert.deepEqual([...data.subarray(j,j+4)],want);
  }else{
   assert.deepEqual(v.rects,[]);assert.equal(v.video.needsDecoderReset,decoderReset);
   assert.deepEqual(v.video.region,{x:0,y:0,width:320,height:180});packets.push(Buffer.from(v.video.data));
  }
 }
 assert.deepEqual(Buffer.concat(packets),await readFile(fixture))
 console.log('PASS actual browser WASM hybrid Session stdio: ordered RGBA/H264/repair, exact IDR+delta, 37-byte fragmentation');ok=true;
}finally{a.close(id);child.stdin.end();child.kill();process.exit(ok?0:1)}
