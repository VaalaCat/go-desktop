import {WASI} from 'node:wasi';
import {readFile} from 'node:fs/promises';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
const [wasm,peer,fixture,mode]=process.argv.slice(2);
const roi=mode==='region';assert(roi||mode==='hybrid');
const wasi=new WASI({version:'preview1',args:[],env:{},preopens:{}});
const inst=await WebAssembly.instantiate(await WebAssembly.compile(await readFile(wasm)),wasi.getImportObject());wasi.initialize(inst);
const e=inst.exports,create=roi?e.gd_native_region_client_create_with_codecs:e.gd_native_hybrid_client_create_with_codecs;
const id=create(101,100000,1,0,4|8),p=e.gd_alloc(64),meta=e.gd_alloc(88);assert(id&&p&&meta);
const child=spawn(peer,[fixture,mode],{stdio:['pipe','pipe','pipe']});let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x);
const mem=()=>new Uint8Array(e.memory.buffer),view=()=>new DataView(e.memory.buffer);
async function pump(){
 let n=e.gd_drain(id,p,37);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(mem().slice(p,p+n))))await once(child.stdin,'drain');
 if(incoming.length){const k=Math.min(37,incoming.length);mem().set(incoming.subarray(0,k),p);n=e.gd_feed(id,p,k);assert(n>=0&&n<=k);incoming=incoming.subarray(n)}
 e.gd_step();await new Promise(r=>setTimeout(r,0))
}
async function until(fn){const start=Date.now();while(!fn()){await pump();assert.notEqual(e.gd_status(id),4,log);assert(Date.now()-start<20000,log)}}
try{
 const input=await readFile(fixture);
 for(let k=1;k<=3;k++){
  await until(()=>e.gd_native_visual_copy_v3(id,0,0,meta)===-2);
  assert.equal(e.gd_native_visual_copy(id,0,0,meta),-1);assert.equal(e.gd_native_visual_copy_v2(id,0,0,meta),-1);
  assert.equal(e.gd_native_visual_copy_v3(id,0,0,meta),-2);
  const m=view(),get=o=>m.getUint32(meta+o,true);
  const n=get(28),nb=get(48),nv=get(52),cn=get(60),dn=get(64);
  assert.equal(m.getBigUint64(meta,true),BigInt(k));assert.equal(get(8),k===1?1:roi?3:2);assert.equal(get(12),roi?320:160);assert.equal(get(16),roi?192:96);
  assert.equal(n,nb+nv);assert.equal(nv,cn+dn);
  if(k===1){assert(nb>0);assert.equal(nv,0);assert.equal(get(56),0);assert.equal(get(68),0)}
  else{
   assert.equal(get(56),3);assert.equal(get(68),90000);assert.equal(m.getBigInt64(meta+72,true),k===2?0n:9000n);assert.equal(get(80),k===2?1:0);
   assert.equal(cn,k===2?14:0);assert.equal(get(84),0);
   if(roi){assert.deepEqual([get(32),get(36),get(40),get(44)],[64,32,160,96]);assert.equal(nb,320*192*4)}else assert.equal(nb,0);
  }
  const dst=e.gd_alloc(n);assert(dst);
  const before=Buffer.from(mem().slice(meta,meta+88));assert.equal(e.gd_native_visual_copy_v3(id,dst,n-1,meta),-2);
  assert.deepEqual(Buffer.from(mem().slice(meta,meta+88)),before);
  assert.equal(e.gd_native_visual_copy_v3(id,dst,n,meta),1);assert.deepEqual(Buffer.from(mem().slice(meta,meta+88)),before);
  const data=Buffer.from(mem().slice(dst,dst+n));e.gd_free(dst);
  if(k>1){assert.deepEqual(data.subarray(nb,nb+cn),k===2?input.subarray(0,14):Buffer.alloc(0));assert.deepEqual(data.subarray(nb+cn),k===2?input.subarray(14,988):input.subarray(988));if(roi)assert.deepEqual([...data.subarray(0,4)],[k*30,200,50,255])}
 }
 console.log('PASS WASI modern visual',mode,': exact and real AV1 packet bytes, v3 metadata/config lengths, query/short buffer atomic, fragmented stdio');
}finally{e.gd_close(id);e.gd_free(p);e.gd_free(meta);child.stdin.end();child.kill()}
