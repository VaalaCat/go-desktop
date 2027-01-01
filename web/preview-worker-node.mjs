// Exercise the real worker scheduling code with controlled asynchronous image
// decode; the protocol/WASM integration is separately tested end to end.
import assert from 'node:assert/strict';
import vm from 'node:vm';
import {readFile} from 'node:fs/promises';
import {setTimeout as tick} from 'node:timers/promises';

const source=await readFile(new URL('./desktop-worker.js',import.meta.url),'utf8');
const visuals=[],messages=[],decodes=[],drawn=[],clears=[];
let changed,active=0,peak=0;
const api={
 abiVersion:1,sessionVersion:()=>1,createNativeLaneClient:()=>1,
 onChange:(_,fn)=>{changed=fn},status:()=>({status:2}),desktopCapabilities:()=>0,
 nativeClipboardSnapshot:()=>null,cursorInfo:()=>null,takeOperationError:()=>null,
 nextVisual:()=>visuals.shift()??null,drainNativeLane:()=>0,nativeExtensionFeatures:()=>0,
 endNativeLane:()=>0,close:()=>{},
};
const self={GoDesktop:api};
const ctx={clearRect(){}};
const preview={width:1,height:1,getContext:()=>({
 clearRect(x,y,w,h){clears.push([x,y,w,h])},
 drawImage(image,x,y){drawn.push([x,y,image.mime])},
})};
vm.runInNewContext(source,{
 self,Blob,Uint8Array,queueMicrotask,setTimeout,clearTimeout,
 postMessage:m=>messages.push(m),
 createImageBitmap:blob=>new Promise(resolve=>{
  active++;peak=Math.max(peak,active);
  decodes.push({mime:blob.type,resolve:()=>{active--;resolve({mime:blob.type,close(){}})}})
 }),
});
const push=v=>{visuals.push(v);changed?.()};
const send=opts=>self.onmessage({data:opts});
const wait=async predicate=>{for(let i=0;i<100&&!predicate();i++)await tick(1);assert(predicate(),JSON.stringify(messages.filter(m=>m.kind==='error')))};
send({kind:'init',canvas:{width:1,height:1,getContext:()=>ctx},preview});
visuals.push({width:256,height:256,sequence:'1',isFullFrame:true,rects:[],preview:{reset:true,clear:[],rects:[]}});
send({kind:'startSession',generation:1,options:{protocol:'native',lanes:['control','picture','preview'],codecs:'none',capacity:4096,maxPixels:65536,maxQueuedBytes:65536,timeoutMs:1000}});
await wait(()=>messages.some(m=>m.kind==='frame'));
const tiles=Array.from({length:40},(_,i)=>({x:(i%8)*32,y:Math.floor(i/8)*32,width:32,height:32,kind:i<20?'jpeg':'png',data:Uint8Array.of(1,2,3)}));
push({width:256,height:256,sequence:'1',isPreviewOnly:true,rects:[],preview:{reset:false,clear:[],rects:tiles}});
await wait(()=>decodes.length===8);
assert(decodes.every(x=>x.mime==='image/png')); // exact tiles prioritized
const clearCount=clears.length;
push({width:256,height:256,sequence:'2',isFullFrame:true,rects:[]});
await wait(()=>messages.filter(m=>m.kind==='frame').length===2);
assert.equal(clears.length,clearCount,'older reliable frame must not clear newer overlay');
const stale=[tiles[20],tiles[1]].map(({x,y,width,height})=>({x,y,width,height}));
push({width:256,height:256,sequence:'3',isPreviewOnly:true,rects:[],preview:{reset:false,clear:stale,rects:[]}});
await wait(()=>clears.length===clearCount+2);
let n=0;
while(n<39){
 await wait(()=>decodes.length>n);
 decodes[n++].resolve();
 await tick(0);
}
await wait(()=>drawn.length===38);
assert(peak<=8);
assert(!drawn.some(([x,y])=>stale.some(r=>x===r.x&&y===r.y)));
assert(drawn.some(r=>r[2]==='image/png')&&drawn.some(r=>r[2]==='image/jpeg'));
send({kind:'closeSession',generation:1});
console.log('PASS worker: 40 preview cells, bounded decode concurrency, retained newer overlay across older reliable frame, stale active/queued cells invalidated');
