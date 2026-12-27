import {readFile} from 'node:fs/promises';
import {pathToFileURL} from 'node:url';
import {resolve} from 'node:path';
import {spawn} from 'node:child_process';
import {once} from 'node:events';
import assert from 'node:assert/strict';
import {exerciseExtensions} from '../examples/native-extensions-fixture.mjs';
const [wasm,wasmExec,peer]=process.argv.slice(2);
await import(pathToFileURL(resolve(wasmExec)).href);
const go=new Go(),{instance}=await WebAssembly.instantiate(await readFile(wasm),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
const api=globalThis.GoDesktop;
assert.equal(api.createNativeExtendedClient(101,100000,false,0,0,[],31,5000,0,0),0);
assert.equal(api.createNativeExtendedClient(101,100000,true,0,0,[],32,5000,0,0),0);
const id=api.createNativeExtendedClient(101,100000,true,48,0,[],31,5000,0,0);assert(id);
const child=spawn(peer,[],{stdio:['pipe','pipe','pipe']});
let incoming=Buffer.alloc(0),log='';
child.stdout.on('data',x=>incoming=Buffer.concat([incoming,x]));child.stderr.on('data',x=>log+=x.toString());
async function pump(){
 const tmp=new Uint8Array(37),n=api.drain(id,tmp);assert(n>=0);
 if(n&&!child.stdin.write(Buffer.from(tmp.slice(0,n))))await once(child.stdin,'drain');
 if(incoming.length){const k=Math.min(37,incoming.length),m=api.feed(id,new Uint8Array(incoming.subarray(0,k)));assert(m>=0&&m<=k);incoming=incoming.subarray(m);}
 await new Promise(r=>setTimeout(r,0));
}
async function until(fn){let r,start=Date.now();while(!(r=fn())){await pump();assert.notEqual(api.status(id).status,4,log);assert(Date.now()-start<15000,log);}return r;}
// Check settlement while pumping both directions, not before pumping.
async function rpc(promise){
 assert(promise instanceof Promise);
 let result;
 promise.then(value=>result={value},error=>result={error});
 const reply=await until(()=>result);
 if(reply.error)throw reply.error;
 return reply.value;
}
try{
 await until(()=>api.nativeExtensionFeatures(id)===31);
 const caps=api.desktopCapabilities(id);
 assert.equal(Math.floor(caps/2**32)%2,1);
 assert.equal(caps & 0xc0,0xc0);
 assert.deepEqual(await rpc(api.listDisplays(id)),[{ID:'fixture-display',Name:'Fixture display'}]);
 assert.deepEqual(await rpc(api.displayModes(id,'fixture-display')),[{ID:'fixture-mode',PixelSize:{X:64,Y:48},Current:true}]);
 await rpc(api.setDisplayMode(id,'fixture-display','fixture-mode'));
 await rpc(api.switchDisplay(id,'fixture-display'));
 await until(()=>api.nextVisual(id));
 await assert.rejects(rpc(api.resizeDesktop(id,65,49)),{code:"unsupported"});
 assert.equal(api.takeOperationError(id),null);
 await rpc(api.resizeDesktop(id,80,50));
 const resized=await until(()=>api.nextVisual(id));
 assert.equal(resized.width,80);assert.equal(resized.height,50);assert(resized.isFullFrame);
 await exerciseExtensions({
  begin:async(q,b)=>{assert.equal(api.beginNativeExtension(id,JSON.stringify(q),new Uint8Array(b)),0);assert.equal(api.beginNativeExtension(id,JSON.stringify(q),new Uint8Array(b)),-2,'one pending extension only');},
  take:async()=>{const out=await until(()=>api.takeNativeExtension(id));return {metadata:JSON.parse(out.metadata),data:out.data};}
 });
 assert(log.includes('UPLOAD PASS')&&log.includes('SEMANTIC PASS')&&log.includes('VIRTUAL PASS'),log);
 console.log('PASS real JS/WASM extension host, 37B fragmented stdio');
}finally{api.close(id);child.stdin.end();child.kill();}
process.exit(0);
