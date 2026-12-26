// Actual Go WASI reactor + actual stdio peer with H264 test-only fixture.
import {WASI} from 'node:wasi';
import {readFile,writeFile,mkdir} from 'node:fs/promises';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
import {width,height,roi,verifyBackground} from './region-fixture-check.mjs';
const [wasm,peer,fixture,out,mode]=process.argv.slice(2);
const exact=mode==="exact"||mode==="auto"||mode==="rich-exact";
const rich=mode==="rich"||mode==="rich-exact";
const wasi=new WASI({version:'preview1',args:[],env:{},preopens:{}});
const inst=await WebAssembly.instantiate(await WebAssembly.compile(await readFile(wasm)),wasi.getImportObject());wasi.initialize(inst);
const e=inst.exports,id=e.gd_native_region_client_create(101,500000,1,0),p=e.gd_alloc(64),meta=e.gd_alloc(56);assert(id);
const child=spawn(peer,mode?[fixture,mode]:[fixture],{stdio:['pipe','pipe','pipe']});let incoming=Buffer.alloc(0),log='',offset=0;const wire=[];
child.stdout.on('data',x=>{incoming=Buffer.concat([incoming,x]);wire.push(x)});child.stderr.on('data',x=>log+=x);
const mem=()=>new Uint8Array(e.memory.buffer),view=()=>new DataView(e.memory.buffer);
async function pump(){
 let n=e.gd_drain(id,p,37);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(mem().slice(p,p+n))))await once(child.stdin,'drain');
 if(incoming.length){const k=Math.min(37,incoming.length);mem().set(incoming.subarray(0,k),p);n=e.gd_feed(id,p,k);assert(n>=0&&n<=k);incoming=incoming.subarray(n)}
 e.gd_step();await new Promise(r=>setTimeout(r,0))
}
async function until(fn){const start=Date.now();while(!fn()){await pump();assert(Date.now()-start<20000,log)}}
const packets=[];
const encoded=()=> (log.match(/encoded region/g)||[]).length;
function replySize(){
 // Read this response's header rather than attributing prefetched bytes to it.
 const bytes=Buffer.concat(wire);
 if(offset===0){assert.equal(bytes[0],1);offset=12+bytes.readUInt32BE(8);}
 assert.equal(bytes[offset],2);
 const size=12+bytes.readUInt32BE(offset+8);
 offset+=size;assert(offset<=bytes.length);
 return size;
}
try{
 if(out)await mkdir(out,{recursive:true});
 for(const [seq,kind,reset] of (exact?[[1,1,1],[2,1,0],[3,1,0]]:[[1,1,1],[2,3,1],[3,3,0],[3,1,1]])){
  await until(()=>e.gd_native_visual_copy_v2(id,0,0,meta)===-2);
  const wireBytes=replySize();
  const m=view();assert.equal(m.getBigUint64(meta,true),BigInt(seq));assert.equal(m.getUint32(meta+8,true),kind);assert.equal(m.getUint32(meta+12,true),width);assert.equal(m.getUint32(meta+16,true),height);assert.equal(m.getUint32(meta+24,true),reset);assert.equal(m.getUint32(meta+20,true),width*4);
  const n=m.getUint32(meta+28,true),nb=m.getUint32(meta+48,true),nv=m.getUint32(meta+52,true);assert.equal(n,nb+nv);assert.equal(nb,width*height*4);
  if(kind===3){
   const region=[32,36,40,44].map(o=>m.getUint32(meta+o,true));assert.deepEqual(region,[roi.x,roi.y,roi.width,roi.height]);assert(nv>0);
   assert.equal(e.gd_native_visual_copy(id,0,0,meta),-1,'old API consumed ROI');
  }else assert.equal(nv,0);
  console.log(JSON.stringify({mode:mode||"forced-region",seq,kind,wireBytes,videoBytes:nv}));
  const dst=e.gd_alloc(n);assert(dst);assert.equal(e.gd_native_visual_copy_v2(id,dst,n,meta),1);
  const data=mem().slice(dst,dst+n);e.gd_free(dst);
  const bg=data.subarray(0,nb);verifyBackground(bg,seq,kind===3,rich);
  if(kind===3){packets.push(Buffer.from(data.subarray(nb)));if(out)await writeFile(out+'/outside-'+seq+'.bgra',bg)}
  if(kind===1&&seq===3&&out)await writeFile(out+'/repair.bgra',bg);
 }
 if(!exact)assert.deepEqual(Buffer.concat(packets),await readFile(fixture));
 if(out&&!exact)await writeFile(out+'/received.h264',Buffer.concat(packets));
 console.log(exact?'PASS exact-only same-source baseline':'PASS WASI ROI: exact desktop outside video, actual IDR+delta, stable ROI credit, legacy ABI rejects without consumption, same-seq exact repair');
}finally{e.gd_close(id);e.gd_free(p);e.gd_free(meta);child.stdin.end();child.kill()}
