// Exercise the exact JS/wasm browser binding without a DOM, through the
// actual Go JS runtime. Transport is a bounded host-managed in-memory pump.
import { readFile } from 'node:fs/promises';
import { pathToFileURL } from 'node:url';
import { resolve } from 'node:path';
import assert from 'node:assert/strict';
await import(pathToFileURL(resolve(process.argv[3]??'wasm_exec.js')).href);
const go=new Go();const {instance}=await WebAssembly.instantiate(await readFile(process.argv[2]??'go-desktop-browser.wasm'),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
const a=globalThis.GoDesktop;
const server=a.createServerWithOptions(83,100000,79,52,true,3),client=a.createClientWithOptions(101,100000,true,7);assert(server&&client);
const frame=new Uint8Array(79*52*4);for(let i=0;i<frame.length;i+=4){frame[i]=i%127;frame[i+1]=i%73;frame[i+2]=i%53;frame[i+3]=255;}
assert.equal(a.publishFrame(server,frame,79,52),0);
function link(from,to){let pending=new Uint8Array();const out=new Uint8Array(37);return ()=>{if(!pending.length){const n=a.drain(from,out);assert(n>=0);pending=out.slice(0,n);}if(pending.length){const n=a.feed(to,pending);assert(n>=0);pending=pending.subarray(n);}};}
const ab=link(server,client),ba=link(client,server);async function until(fn){const start=Date.now();for(let i=0;!fn();i++){ab();ba();if(i%32===0)await new Promise(r=>setTimeout(r,0));assert(Date.now()-start<10000,'timeout');}}
await until(()=>a.frameInfo(client).sequence>0);const out=new Uint8Array(frame.length);const snapshot=a.copyFrameSnapshot(client,out);assert.equal(snapshot.bytes,frame.length);assert.equal(snapshot.width,79);assert.equal(snapshot.height,52);assert.deepEqual(out,frame);assert.equal(a.sendKey(client,97,true),0);let ev;await until(()=>!!(ev=a.nextInput(server)));assert.equal(ev.keysym,97);assert.equal(ev.down,true);assert.equal(a.sendClipboard(client,'go-desktop 中文'),0);await until(()=>!!(ev=a.nextInput(server)));assert.equal(ev.text,'go-desktop 中文');
const cursor=new Uint8Array([255,0,0,255,0,255,0,255,0,0,255,255,255,255,255,0]);
const frameSeq=a.frameInfo(client).sequence;
assert.equal(a.publishCursor(server,cursor,2,2,17,23,1,1,true),0);
await until(()=>a.cursorInfo(client)?.visible&&a.cursorInfo(client)?.x===17);
const shape=new Uint8Array(16);const cur=a.copyCursorSnapshot(client,shape);
assert.equal(cur.bytes,16);assert.equal(cur.hotspotX,1);assert.equal(cur.hotspotY,1);assert.equal(shape[0],255);assert.equal(shape[7],255);assert.equal(shape[15],0);
const short=a.copyCursorSnapshot(client,new Uint8Array(1));assert.equal(short.bytes,-2);
let sid=cur.shapeId;assert.equal(a.publishCursor(server,new Uint8Array(),0,0,20,24,0,0,true),0);
await until(()=>a.cursorInfo(client)?.x===20);assert.equal(a.cursorInfo(client).shapeId,sid);assert.equal(a.frameInfo(client).sequence,frameSeq);
assert.equal(a.publishClipboard(server,'remote 中文'),0);
await until(()=>a.clipboardSnapshot(client)?.text==='remote 中文');assert.equal(a.frameInfo(client).sequence,frameSeq);
a.close(client);a.close(server);console.log('PASS JS/WASM browser binding: two sessions, 37-byte fragmented host transport, pixel-perfect frame, independent cursor shape/position, bidirectional clipboard, no pixel sequence change on metadata-only updates.');process.exit(0);
