// Usage: node --no-warnings native-hybrid-roundtrip.mjs reactor.wasm hybridpeer fixture.h264
import {WASI} from 'node:wasi';
import {readFile} from 'node:fs/promises';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
const [wasm,peer,fixture,mode]=process.argv.slice(2);
const retained=mode==="retained";
const wasi=new WASI({version:'preview1',args:[],env:{},preopens:{}});
const inst=await WebAssembly.instantiate(await WebAssembly.compile(await readFile(wasm)),wasi.getImportObject());wasi.initialize(inst);
const e=inst.exports,id=e.gd_native_hybrid_client_create(101,100000,1,0),p=e.gd_alloc(64),meta=e.gd_alloc(32);assert(id);
const child=spawn(peer,retained?[fixture,mode]:[fixture],{stdio:['pipe','pipe','pipe']});
let incoming=Buffer.alloc(0),log='';const wire=[];child.stdout.on('data',x=>{incoming=Buffer.concat([incoming,x]);wire.push(Buffer.from(x))});child.stderr.on('data',x=>log+=x);
const mem=()=>new Uint8Array(e.memory.buffer),view=()=>new DataView(e.memory.buffer);
async function pump(){
 let n=e.gd_drain(id,p,37);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(mem().slice(p,p+n))))await once(child.stdin,'drain');
 if(incoming.length){const k=Math.min(37,incoming.length);mem().set(incoming.subarray(0,k),p);n=e.gd_feed(id,p,k);assert(n>=0&&n<=k);incoming=incoming.subarray(n)}
 e.gd_step();await new Promise(r=>setTimeout(r,0))
}
async function until(fn){const start=Date.now();while(!fn()){await pump();assert(Date.now()-start<15000,log)}}
const encoded=()=> (log.match(/encoded packet/g)||[]).length;
const expect=[[1n,1,1],[2n,2,1],[3n,2,0],[3n,1,1]],packets=[];
try{
 for(let k=0;k<expect.length;k++){
  await until(()=>e.gd_native_visual_copy(id,0,0,meta)===-2);
  const [seq,kind,reset]=expect[k];assert.equal(view().getBigUint64(meta,true),seq);
  assert.equal(view().getUint32(meta+8,true),kind);assert.equal(view().getUint32(meta+12,true),320);assert.equal(view().getUint32(meta+16,true),180);assert.equal(view().getUint32(meta+20,true),kind===1?1280:0);assert.equal(view().getUint32(meta+24,true),reset);
  const n=view().getUint32(meta+28,true);assert(n>0);
   const expectedEncoded=k===0?1:2;
   await until(()=>encoded()>=expectedEncoded);
   for(let i=0;i<10;i++)await pump();
   assert.equal(encoded(),expectedEncoded,'wrong number of encoded packets in the visual window');
  const dst=e.gd_alloc(n);assert(dst);assert.equal(e.gd_native_visual_copy(id,dst,n,meta),1);
  const data=mem().slice(dst,dst+n);e.gd_free(dst);
  if(kind===1){
   assert.equal(data.length,320*180*4);
   if(retained){for(let i=0;i<320*180;i++){const x=i%320,y=Math.floor(i/320);const want=[(x*7+y*3)&255,(Math.floor(x/3)^y)&255,(x+y*11)&255,255];if(k===3&&x===6&&y===5)want[0]^=77;assert.deepEqual(Array.from(data.subarray(i*4,i*4+4)),want)}}
   else{const want=k===0?[20,40,60,255]:[110,35,175,255];for(let j=0;j<data.length;j+=4)assert.deepEqual(Array.from(data.subarray(j,j+4)),want)}
  }
  else packets.push(Buffer.from(data))
 }
 assert.deepEqual(Buffer.concat(packets),await readFile(fixture));
 if(retained){
   let parsed=false;const w=Buffer.concat(wire);
   for(let p=0;p+12<=w.length;){const kind=w[p],len=w.readUInt32BE(p+8),start=p+12,end=start+len;if(end>w.length)break;
     if(kind===2&&len>=36&&w[start]===1&&w[start+4]===1&&w.readBigUInt64BE(start+12)===3n){
       assert.equal(w[start+5]&1,0,'used full instead of retained delta');
       assert.equal(w.readBigUInt64BE(start+20),1n);
       assert(len<1000);parsed=true;
     }
     p=end;
   }
   assert(parsed,'retained exact repair not seen on wire');
   console.log('PASS WASI actual retained exact repair: prior exact seq1 -> H264 seq2/3 -> seq3 delta from seq1, reset and pixel-perfect output');
 }
 console.log('PASS actual Go WASI hybrid Session stdio: exact BGRA -> real H264 IDR/delta -> same-seq exact idle repair, 37-byte fragmentation, non-consuming query and two-request window');
}finally{e.gd_close(id);e.gd_free(p);e.gd_free(meta);child.stdin.end();child.kill()}
