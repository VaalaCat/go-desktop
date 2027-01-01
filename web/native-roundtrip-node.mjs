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
// Compare the declaration with functions on the actual loaded WASM object.
const declarations=await readFile(new URL('./go-desktop.d.ts',import.meta.url),'utf8');
const [,api]=declarations.match(/^export interface GoDesktopAPI \{([\s\S]*?)^\}/m);
const declared=Array.from(api.matchAll(/^\s*(\w+)\??\(/gm),m=>m[1]);
assert.deepEqual(declared.sort(),Object.keys(a).filter(k=>typeof a[k]==='function').sort());
assert.equal(a.sessionVersion(),1);
const handshakeTimeout=a.createNativeExtendedClient(101,100000,true,0,0,[],0,5,0,0);
assert(handshakeTimeout);
await new Promise(resolve=>a.onChange(handshakeTimeout,()=>{
  if(a.status(handshakeTimeout).status===4)resolve();
}));
assert.equal(typeof a.status(handshakeTimeout).error.code, 'string');
a.close(handshakeTimeout);
const badPeer=a.createNativeClient(101,100000,true,0);
assert(badPeer);
try {
 const failed=new Promise(resolve=>a.onChange(badPeer,()=>{
  if(a.status(badPeer).status===4)resolve();
 }));
 const header=Uint8Array.of(1,1,0,0,0,0,0,0,0,0,0,0);
 assert.equal(a.feed(badPeer,header),header.length);
 await failed;
 assert.equal(a.status(badPeer).error.message,'session: invalid wire message: viewer.wire_header kind=1');
}finally{a.close(badPeer);}

const server=a.createNativeServer(83,100000,79,52,true,7|192),client=a.createNativeClient(101,100000,true,7);assert(server&&client);
const frame=new Uint8Array(79*52*4);for(let i=0;i<frame.length;i+=4){frame[i]=i%127;frame[i+1]=i%73;frame[i+2]=i%53;frame[i+3]=255;}
assert.equal(a.publishFrame(server,frame,79,52),0);
function link(from,to){let pending=new Uint8Array();const out=new Uint8Array(37);return ()=>{if(!pending.length){const n=a.drain(from,out);assert(n>=0);pending=out.slice(0,n);}if(pending.length){const n=a.feed(to,pending);assert(n>=0);pending=pending.subarray(n);}};}
const ab=link(server,client),ba=link(client,server);async function until(fn){const start=Date.now();for(let i=0;!fn();i++){ab();ba();if(i%32===0)await new Promise(r=>setTimeout(r,0));assert(Date.now()-start<10000,'timeout');}}
const out=new Uint8Array(frame.length);
let visual;
await until(()=>!!(visual=a.nextVisual(client)));
function draw(update,target){
 assert.equal(update.video,undefined);
 for(const {x,y,width,height,kind,data} of update.rects){
  assert.equal(kind,'rgba');assert.equal(data.length,width*height*4);
  for(let row=0;row<height;row++)for(let col=0;col<width;col++){
   const src=(row*width+col)*4,dst=((y+row)*update.width+x+col)*4;
   target.set([data[src+2],data[src+1],data[src],data[src+3]],dst);
  }
 }
}
assert.equal(visual.isFullFrame,true);assert.equal(visual.width,79);assert.equal(visual.height,52);
draw(visual,out);assert.deepEqual(out,frame);
assert.equal(Math.floor(a.desktopCapabilities(client)/2**32)%2,0);
assert.equal(a.sendKey(client,97,true),0);let ev;await until(()=>!!(ev=a.nextInput(server)));assert.equal(ev.keysym,97);assert.equal(ev.down,true);assert.equal(a.sendClipboard(client,'go-desktop 中文'),0);await until(()=>!!(ev=a.nextInput(server)));assert.equal(ev.text,'go-desktop 中文');
assert.equal(a.sendPhysicalKey(client,4,true),0);await until(()=>!!(ev=a.nextInput(server)));assert.equal(ev.kind,4);assert.equal(ev.keysym,4);assert.equal(ev.down,true);
assert.equal(Math.floor(a.desktopCapabilities(client)/2**44)%2,1);
assert.equal(a.sendScroll(client,12,14,1,3,-7,79,52,false),0);
await until(()=>!!(ev=a.nextInput(server)));assert.equal(ev.kind,8);assert.equal(ev.unit,1);assert.equal(ev.dx,3);assert.equal(ev.dy,-7);assert.equal(ev.frameWidth,79);assert.equal(ev.frameHeight,52);assert.equal(ev.end,false);
assert.equal(a.sendScroll(client,12,14,1,0,0,79,52,true),0);
await until(()=>!!(ev=a.nextInput(server)));assert.equal(ev.end,true);
assert.equal(a.typeText(client,'中文😀'),0);await until(()=>!!(ev=a.nextInput(server)));assert.equal(ev.kind,5);assert.equal(ev.text,'中文😀');
const png=new Uint8Array(Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z9DwHwAGAAJ/IQJzOwAAAABJRU5ErkJggg==','base64'));
assert.equal(a.sendClipboardContent(client,'text+PNG',png),0);await until(()=>!!(ev=a.nextInput(server)));assert.equal(ev.kind,3);assert.equal(ev.text,'text+PNG');assert.deepEqual(ev.png,png);
assert.equal(a.publishClipboardContent(server,'remote PNG',png),0);await until(()=>a.nativeClipboardSnapshot(client)?.text==='remote PNG');assert.deepEqual(a.nativeClipboardSnapshot(client).png,png);
assert.equal(a.createNativeClient(100,100,false,7),0);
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
const next=frame.slice();next[0]^=255;assert.equal(a.publishFrame(server,next,79,52),0);await until(()=>!!(visual=a.nextVisual(client)));assert.equal(visual.isFullFrame,false);assert(visual.rects.reduce((n,r)=>n+r.data.length,0)<out.length);draw(visual,out);assert.deepEqual(out,next);
const seq=a.frameInfo(client).sequence;assert.equal(a.publishFrame(server,next,79,52),0);for(let i=0;i<200;i++){ab();ba();if(i%32===0)await new Promise(r=>setTimeout(r,0));}assert.equal(a.frameInfo(client).sequence,seq);
const resized=next.slice(0,65*52*4);assert.equal(a.publishFrame(server,resized,65,52),0);await until(()=>!!(visual=a.nextVisual(client)));assert.equal(visual.width,65);assert.equal(visual.isFullFrame,true);draw(visual,out);assert.deepEqual(out.slice(0,resized.length),resized);
// A queue-full release was not accepted; retain and retry it after the earlier events.
let sent=0;
while(sent<200 && a.sendKey(client,200+sent,true)===0)sent++;
assert(sent>=128 && sent<200);
assert.equal(a.sendKey(client,200,false),-3);
let released=false,received=0;
await until(()=>{
 if(!released){const n=a.sendKey(client,200,false);assert(n===0||n===-3);released=n===0;}
 const event=a.nextInput(server);
 if(!event)return false;
 if(received===sent){assert(released);assert.equal(event.keysym,200);assert.equal(event.down,false);return true;}
 assert.equal(event.keysym,200+received++);assert.equal(event.down,true);
 return false;
});
assert.equal(a.takeOperationError(client),null);
a.close(client);a.close(server);console.log('PASS Direct Session JS/WASM browser binding: two sessions, 37-byte fragmented host transport, pixel-perfect full/delta/resized frames, static suppression, HID and Unicode text, independent cursor shape/position, bidirectional UTF-8 + PNG clipboard, no pixel sequence change on metadata-only updates.');process.exit(0);
