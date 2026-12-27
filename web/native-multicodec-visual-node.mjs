import {readFile} from 'node:fs/promises';
import {pathToFileURL} from 'node:url';
import {resolve} from 'node:path';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
const [wasm,wasmExec,peer,fixture,mode]=process.argv.slice(2);
const roi=mode==='region';assert(roi||mode==='hybrid');
await import(pathToFileURL(resolve(wasmExec)).href);
const go=new Go(),{instance}=await WebAssembly.instantiate(await readFile(wasm),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
const a=globalThis.GoDesktop,create=roi?a.createNativeRegionClientWithCodecs:a.createNativeHybridClientWithCodecs;
const id=create(101,100000,true,0,['av1','vp8']);assert(id);
const child=spawn(peer,[fixture,mode],{stdio:['pipe','pipe','pipe']});
let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x.toString());
async function pump(){const buf=new Uint8Array(37),n=a.drain(id,buf);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(buf.slice(0,n))))await once(child.stdin,'drain');if(incoming.length){const size=Math.min(37,incoming.length),m=a.feed(id,new Uint8Array(incoming.subarray(0,size)));assert(m>=0&&m<=size);incoming=incoming.subarray(m);}await new Promise(r=>setTimeout(r,0));}
try{
 const input=await readFile(fixture);
 for(let k=1;k<=3;k++){
  let update;const start=Date.now();
  while(!(update=a.nextVisual(id))){
   await pump();
   assert.notEqual(a.status(id).status,4,a.status(id).error);assert(Date.now()-start<15000,log);
  }
  assert.equal(update.isFullFrame,k===1);assert.equal(update.width,roi?320:160);assert.equal(update.height,roi?192:96);
  if(k===1){assert.equal(update.video,undefined);assert.equal(update.rects.length,1);assert.equal(update.rects[0].data.length,update.width*update.height*4);continue}
  const q=update.video;assert.equal(q.codec,'av1');
  if(roi){
   assert.deepEqual(q.region,{x:64,y:32,width:160,height:96});
   assert(update.rects.length>0);assert.deepEqual([...update.rects[0].data.subarray(0,4)],[50,200,k*30,255]);
  }else{assert.deepEqual(update.rects,[]);assert.deepEqual(q.region,{x:0,y:0,width:160,height:96});}
  assert.equal(q.keyframe,k===2);assert.equal(q.needsDecoderReset,k===2);assert.equal(q.pts,k===2?'0':'9000');assert.equal(q.timeScale,90000);
  assert.deepEqual(Buffer.from(q.config),k===2?input.subarray(0,14):Buffer.alloc(0));
  assert.deepEqual(Buffer.from(q.data),k===2?input.subarray(14,988):input.subarray(988));
 }
 console.log('PASS JS/WASM modern visual',mode,': exact and actual AV1 packet bytes, typed ROI/PTS/codec/config, fragmented real Session stdio');
}finally{a.close(id);child.stdin.end();child.kill();}
process.exit(0);
