import { WASI } from 'node:wasi';
import { readFile } from 'node:fs/promises';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import assert from 'node:assert/strict';
// Usage: node --no-warnings this.mjs reactor.wasm videopeer fixture.h264
const [wasm,peer,fixture]=process.argv.slice(2);
const wasi=new WASI({version:'preview1',args:[],env:{},preopens:{}});
const i=await WebAssembly.instantiate(await WebAssembly.compile(await readFile(wasm)),wasi.getImportObject());wasi.initialize(i);
const e=i.exports,id=e.gd_native_video_client_create(101,100000,1,0),p=e.gd_alloc(64),meta=e.gd_alloc(24);
assert(id&&p&&meta);
const child=spawn(peer,[fixture],{stdio:['pipe','pipe','pipe']});
let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x.toString());
const mem=()=>new Uint8Array(e.memory.buffer),view=()=>new DataView(e.memory.buffer);
async function pump(){
 let n=e.gd_drain(id,p,37);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(mem().slice(p,p+n))))await once(child.stdin,'drain');
 if(incoming.length){const size=Math.min(37,incoming.length);mem().set(incoming.subarray(0,size),p);n=e.gd_feed(id,p,size);assert(n>=0&&n<=size);incoming=incoming.subarray(n);}
 e.gd_step();await new Promise(r=>setTimeout(r,0));
}
async function until(fn){const start=Date.now();while(!fn()){await pump();assert(Date.now()-start<15000,log);}}
const encoded=()=> (log.match(/encoded packet/g)||[]).length;
const bytes=[],seqs=[];
try{
 for(let k=1;k<=2;k++){
  await until(()=>e.gd_native_video_copy(id,0,0,meta)===-2);
  assert.equal(view().getBigUint64(meta,true),BigInt(k));assert.equal(view().getUint32(meta+8,true),320);assert.equal(view().getUint32(meta+12,true),180);
  assert.equal(view().getUint32(meta+16,true),k===1?1:0);
  const n=view().getUint32(meta+20,true);assert(n>0);
  await until(()=>encoded()>=k+1);
  for(let j=0;j<10;j++)await pump();
  assert.equal(encoded(),k+1,'taking one packet should allow exactly one replacement');
  const dst=e.gd_alloc(n);assert(dst);
  assert.equal(e.gd_native_video_copy(id,dst,n,meta),1);
  seqs.push(view().getBigUint64(meta,true));
  bytes.push(Buffer.from(mem().slice(dst,dst+n)));e.gd_free(dst);
 }
 assert.deepEqual(seqs,[1n,2n]);assert.deepEqual(Buffer.concat(bytes),await readFile(fixture));
 console.log('PASS WASI direct H264 packet ABI: private real Go Session stdio, exact recorded IDR+delta bytes, 37-byte fragmentation, query preserves the prefetched packet and two-request window');
}finally{e.gd_close(id);e.gd_free(p);e.gd_free(meta);child.stdin.end();child.kill();}
