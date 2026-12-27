// Actual JS/WASM exact client/server roundtrip without requiring a DOM.
// Browser rendering is independently exercised by incremental-live.mjs.
import {readFile} from 'node:fs/promises';
import {pathToFileURL} from 'node:url';
import {resolve} from 'node:path';
import assert from 'node:assert/strict';
await import(pathToFileURL(resolve(process.argv[3]??'wasm_exec.js')).href);
const go=new Go();const {instance}=await WebAssembly.instantiate(await readFile(process.argv[2]??'go-desktop-browser.wasm'),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
const a=globalThis.GoDesktop;
for(const protocol of ['rfb','native']) {
  const native=protocol==='native';
  const w=640,h=360;
  const s=native?a.createNativeServer(32768,w*h,w,h,true,0):a.createServerWithOptions(32768,w*h,w,h,true,0);
  const c=native?a.createNativeClient(32768,w*h,true,0):a.createClientWithOptions(32768,w*h,true,4);
  assert(s&&c);
  const pending=[new Uint8Array(),new Uint8Array()],scratch=new Uint8Array(4096);
  function pump(from,to,index){let p=pending[index];if(!p.length){const n=a.drain(from,scratch);assert(n>=0);p=scratch.slice(0,n);}if(p.length){const n=a.feed(to,p);assert(n>=0);p=p.subarray(n);}pending[index]=p;}
  async function until(test){const start=Date.now();for(let i=0;!test();i++){pump(s,c,0);pump(c,s,1);if(i%16===0)await new Promise(r=>setTimeout(r,0));assert(Date.now()-start<15000,'timeout '+protocol);}}
  let expected=new Uint8Array(w*h*4),rendered,pix=new Uint8Array(w*h*4),seq=0;
  function fill(p,width,x,y,ww,hh,v){for(let row=y;row<y+hh;row++)for(let col=x;col<x+ww;col++)p.set([v,v^0x52,v^0x94,255],(row*width+col)*4);}
  fill(expected,w,0,0,w,h,60);assert.equal(a.publishFrame(s,expected,w,h),0);
  await until(()=>a.frameInfo(c).sequence>0);
  function copy(after){const d=a.copyFrameDelta(c,after,pix);assert(d);assert.equal(d.bytes,d.requiredBytes);if(d.full)rendered=new Uint8Array(d.width*d.height*4);else assert.equal(d.base,seq);
    let offset=0;for(const r of d.rects){for(let row=r.y;row<r.y+r.height;row++){const n=r.width*4;rendered.set(pix.subarray(offset,offset+n),(row*d.width+r.x)*4);offset+=n;}}
    assert.equal(offset,d.bytes);assert.deepEqual(rendered,expected);seq=d.sequence;return d;}
  const short=new Uint8Array([0xaa]);const first=a.copyFrameDelta(c,0,short);assert.equal(first.bytes,-2);assert.equal(first.requiredBytes,expected.length);assert.equal(short[0],0xaa);assert(copy(0).full);
  fill(expected,w,9,9,10,10,20);assert.equal(a.publishFrame(s,expected,w,h),0);await until(()=>a.frameInfo(c).sequence>seq);
  let d;
  if(!native){const middle=a.frameInfo(c).sequence;fill(expected,w,500,250,5,5,150);assert.equal(a.publishFrame(s,expected,w,h),0);await until(()=>a.frameInfo(c).sequence>middle);}
  const short2=a.copyFrameDelta(c,seq,new Uint8Array(1));assert.equal(short2.bytes,-2);assert.equal(short2.full,false);assert(short2.requiredBytes<expected.length);
  d=copy(seq);assert(!d.full);assert(d.bytes<expected.length);
  console.log(JSON.stringify({protocol,width:w,height:h,fullBytes:expected.length,incrementalBytes:d.bytes,rects:d.rects.length,skippedPublishedUpdate:!native}));
  // Recovery after an unknown/stale host base must be full.
  fill(expected,w,300,150,10,10,90);assert.equal(a.publishFrame(s,expected,w,h),0);await until(()=>a.frameInfo(c).sequence>seq);assert(copy(0).full);
  expected=new Uint8Array(320*240*4);fill(expected,320,0,0,320,240,122);assert.equal(a.publishFrame(s,expected,320,240),0);await until(()=>a.frameInfo(c).sequence>seq);d=copy(seq);assert(d.full);assert.equal(d.width,320);assert.equal(d.height,240);
  a.close(c);a.close(s);
}
console.log('PASS actual JS/WASM RFB and Native Session packed deltas, short non-consuming retries, skipped RFB updates, full recovery and resize.');process.exit(0);
