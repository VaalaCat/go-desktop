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
assert.equal(a.createNativeVideoClient(101,100000,false,0),0);
const id=a.createNativeVideoClient(101,100000,true,0);assert(id);
const child=spawn(peer,[fixture],{stdio:['pipe','pipe','pipe']});
let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x.toString());
async function pump(){const buf=new Uint8Array(37),n=a.drain(id,buf);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(buf.slice(0,n))))await once(child.stdin,'drain');if(incoming.length){const size=Math.min(37,incoming.length),m=a.feed(id,new Uint8Array(incoming.subarray(0,size)));assert(m>=0&&m<=size);incoming=incoming.subarray(m);}await new Promise(r=>setTimeout(r,0));}
const bytes=[];
try{
 for(let k=1;k<=2;k++){
  let packet;const start=Date.now();while(!(packet=a.nextVisual(id))){await pump();assert(Date.now()-start<15000,log);}
  assert.equal(packet.width,320);assert.equal(packet.height,180);
  assert.equal(packet.isFullFrame,false);assert.deepEqual(packet.rects,[]);
  assert.deepEqual(packet.video.region,{x:0,y:0,width:320,height:180});
  assert.equal(packet.video.needsDecoderReset,k===1);assert.equal(packet.video.codec,'h264');
  assert(packet.video.data instanceof Uint8Array);bytes.push(Buffer.from(packet.video.data));
 }
 assert.deepEqual(Buffer.concat(bytes),await readFile(fixture));assert.equal(a.frameInfo(id).sequence,0);
 console.log('PASS Browser Go JS/WASM direct H264 packet ABI: private real Go Session stdio, ordered exact recorded access units, no CPU frame, 37-byte fragmentation');
}finally{a.close(id);child.stdin.end();child.kill();}
process.exit(0);
