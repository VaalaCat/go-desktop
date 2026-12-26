import { WASI } from 'node:wasi';
import { readFile } from 'node:fs/promises';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import assert from 'node:assert/strict';
const [wasm,peer,fixture]=process.argv.slice(2);
const wasi=new WASI({version:'preview1',args:[],env:{},preopens:{}});
const i=await WebAssembly.instantiate(await WebAssembly.compile(await readFile(wasm)),wasi.getImportObject());wasi.initialize(i);
const e=i.exports;
for(const mask of [0,32,128])assert.equal(e.gd_native_video_client_create_with_codecs(101,100000,1,0,mask),0);
assert.equal(e.gd_native_video_client_create_with_codecs(101,100000,0,0,4),0);
const id=e.gd_native_video_client_create_with_codecs(101,100000,1,0,4|16),p=e.gd_alloc(64),meta=e.gd_alloc(56);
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
async function until(fn){const start=Date.now();while(!fn()){await pump();assert.notEqual(e.gd_status(id),4,log);assert(Date.now()-start<15000,log);}}
const encoded=()=> (log.match(/encoded packet/g)||[]).length;
const bytes=[];
try{
 const input=await readFile(fixture);
 for(let k=1;k<=2;k++){
  assert.equal(e.gd_native_video_copy(id,0,0,meta),-1);
  await until(()=>e.gd_native_video_copy_v2(id,0,0,meta)===-2);
  assert.equal(view().getBigUint64(meta,true),BigInt(k));assert.equal(view().getUint32(meta+8,true),160);assert.equal(view().getUint32(meta+12,true),96);
  assert.equal(view().getUint32(meta+16,true),k===1?1:0);
  const n=view().getUint32(meta+20,true);assert.equal(view().getUint32(meta+24,true),3);
  const cn=view().getUint32(meta+28,true),dn=view().getUint32(meta+32,true);assert.equal(cn,k===1?14:0);assert.equal(cn+dn,n);
  assert.equal(view().getUint32(meta+36,true),90000);assert.equal(view().getBigInt64(meta+40,true),k===1?0n:9000n);
  assert.equal(view().getUint32(meta+48,true),k===1?1:0);assert.equal(view().getUint32(meta+52,true),0);
  const before=Buffer.from(mem().slice(meta,meta+56));
  for(let j=0;j<10;j++)await pump();
  assert.equal(encoded(),k+1,'taking one packet should allow exactly one replacement');
  const dst=e.gd_alloc(n);assert(dst);
  assert.equal(e.gd_native_video_copy_v2(id,dst,n-1,meta),-2);
  assert.deepEqual(Buffer.from(mem().slice(meta,meta+56)),before);
  assert.equal(e.gd_native_video_copy_v2(id,dst,n,meta),1);
  assert.deepEqual(Buffer.from(mem().slice(meta,meta+56)),before);
  bytes.push(Buffer.from(mem().slice(dst,dst+n)));e.gd_free(dst);
 }
 assert.deepEqual(Buffer.concat(bytes),input);
 console.log('PASS WASI modern multi-codec ABI: real Session stdio, AV1 config/payload lengths, PTS, query and short buffer atomic, 37-byte fragmentation, no legacy consumes');
}finally{e.gd_close(id);e.gd_free(p);e.gd_free(meta);child.stdin.end();child.kill();}
