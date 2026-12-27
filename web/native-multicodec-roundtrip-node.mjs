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
for(const invalid of [[],['vp9','vp9'],['fake'],['av1','h264','vp8','vp9','h265','fake']])assert.equal(a.createNativeVideoClientWithCodecs(101,100000,true,0,invalid),0);
assert.equal(a.createNativeVideoClientWithCodecs(101,100000,false,0,['av1']),0);
const id=a.createNativeVideoClientWithCodecs(101,100000,true,0,['vp9','av1']);assert(id);
const child=spawn(peer,[fixture],{stdio:['pipe','pipe','pipe']});
let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x.toString());
async function pump(){const buf=new Uint8Array(37),n=a.drain(id,buf);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(buf.slice(0,n))))await once(child.stdin,'drain');if(incoming.length){const size=Math.min(37,incoming.length),m=a.feed(id,new Uint8Array(incoming.subarray(0,size)));assert(m>=0&&m<=size);incoming=incoming.subarray(m);}await new Promise(r=>setTimeout(r,0));}
const bytes=[];
try{
 const input=await readFile(fixture);
 for(let k=1;k<=2;k++){
  let packet;const start=Date.now();
  while(!(packet=a.nextVisual(id))){
   await pump();
   assert.notEqual(a.status(id).status,4,a.status(id).error);
   assert(Date.now()-start<15000,log);
  }
  assert.equal(packet.width,160);assert.equal(packet.height,96);assert.equal(packet.isFullFrame,false);assert.deepEqual(packet.rects,[]);
   packet=packet.video;assert.deepEqual(packet.region,{x:0,y:0,width:160,height:96});
  assert.equal(packet.needsDecoderReset,k===1);assert.equal(packet.keyframe,k===1);assert.equal(packet.codec,'av1');
  assert.equal(packet.pts,k===1?'0':'9000');assert.equal(packet.timeScale,90000);
  assert.deepEqual(Buffer.from(packet.config),k===1?input.subarray(0,14):Buffer.alloc(0));
  assert.deepEqual(Buffer.from(packet.data),k===1?input.subarray(14,988):input.subarray(988));
  bytes.push(Buffer.from(packet.config),Buffer.from(packet.data));
 }
 assert.deepEqual(Buffer.concat(bytes),input);assert.equal(a.frameInfo(id).sequence,0);
 console.log('PASS JS/WASM modern multi-codec ABI: real Session stdio, AV1 config and ordered exact access units, PTS, trusted/codec opt-in, 37-byte fragmentation');
}finally{a.close(id);child.stdin.end();child.kill();}
process.exit(0);
