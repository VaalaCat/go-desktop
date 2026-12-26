import {WASI} from 'node:wasi';
import {readFile} from 'node:fs/promises';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
import {exerciseExtensions} from '../native-extensions-fixture.mjs';
const [wasm,peer]=process.argv.slice(2);
const wasi=new WASI({version:'preview1',args:[],env:{},preopens:{}});
const instance=await WebAssembly.instantiate(await WebAssembly.compile(await readFile(wasm)),wasi.getImportObject());wasi.initialize(instance);
const e=instance.exports;
assert.equal(e.gd_native_extended_client_create(101,100000,0,0,0,0,31),0);
assert.equal(e.gd_native_extended_client_create(101,100000,1,0,0,0,32),0);
const id=e.gd_native_extended_client_create(101,100000,1,0,0,0,31),p=e.gd_alloc(64),info=e.gd_alloc(8);assert(id&&p&&info);
const child=spawn(peer,[],{stdio:['pipe','pipe','pipe']});
let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x.toString());
const mem=()=>new Uint8Array(e.memory.buffer),view=()=>new DataView(e.memory.buffer);
async function pump(){
 let n=e.gd_drain(id,p,37);assert(n>=0);if(n&&!child.stdin.write(Buffer.from(mem().slice(p,p+n))))await once(child.stdin,'drain');
 if(incoming.length){const size=Math.min(37,incoming.length);mem().set(incoming.subarray(0,size),p);n=e.gd_feed(id,p,size);assert(n>=0&&n<=size);incoming=incoming.subarray(n);}
 e.gd_step();await new Promise(r=>setTimeout(r,0));
}
async function until(fn){let r,start=Date.now();while(!(r=fn())){await pump();assert.notEqual(e.gd_status(id),4,log);assert(Date.now()-start<15000,log);}return r;}
try{
 await until(()=>e.gd_native_extension_features(id)===31);
 await exerciseExtensions({
  begin:async(q,b)=>{
   const j=Buffer.from(JSON.stringify(q)),jp=e.gd_alloc(j.length),dp=b.length?e.gd_alloc(b.length):0;assert(jp);
   try{mem().set(j,jp);if(dp)mem().set(b,dp);assert.equal(e.gd_native_extension_begin(id,jp,j.length,dp,b.length),0);
    assert.equal(e.gd_native_extension_begin(id,jp,j.length,dp,b.length),-2,'one pending request');}
   finally{e.gd_free(jp);if(dp)e.gd_free(dp);}
  },
  take:async()=>{
   await until(()=>e.gd_native_extension_copy(id,0,0,0,0,info)===-2);
   const jn=view().getUint32(info,true),dn=view().getUint32(info+4,true),jp=e.gd_alloc(jn),dp=dn?e.gd_alloc(dn):0;
   assert(jn&&jp);
   try{
    assert.equal(e.gd_native_extension_copy(id,jp,jn-1,dp,dn,info),-2);
    assert.equal(view().getUint32(info,true),jn);assert.equal(view().getUint32(info+4,true),dn);
    assert.equal(e.gd_native_extension_copy(id,jp,jn,dp,dn,info),1);
    return {metadata:JSON.parse(Buffer.from(mem().slice(jp,jp+jn)).toString()),data:dp?mem().slice(dp,dp+dn):new Uint8Array(0)};
   }finally{e.gd_free(jp);if(dp)e.gd_free(dp);}
  }
 });
 assert(log.includes('UPLOAD PASS')&&log.includes('SEMANTIC PASS')&&log.includes('VIRTUAL PASS'),log);
 console.log('PASS real WASI extension host, 37B fragmented stdio and atomic short-buffer');
}finally{e.gd_close(id);e.gd_free(p);e.gd_free(info);child.stdin.end();child.kill();}
