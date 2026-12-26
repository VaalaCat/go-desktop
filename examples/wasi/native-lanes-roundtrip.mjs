import {WASI} from 'node:wasi';
import {readFile} from 'node:fs/promises';
import assert from 'node:assert/strict';
const mod=await WebAssembly.compile(await readFile(process.argv[2]??'go-desktop-wasi.wasm'));
const w=480,h=320,sz=w*h*4,cap=65536,q=262144,flags=8|4;
async function instantiate(){
 const wasi=new WASI({version:'preview1',args:[],env:{},preopens:{}});
 const inst=await WebAssembly.instantiate(mod,wasi.getImportObject());wasi.initialize(inst);const e=inst.exports;
 assert.equal(e.gd_abi_version(),1);
 const p=e.gd_alloc(q),meta=e.gd_alloc(88),pixels=e.gd_alloc(sz);
 assert(p&&meta&&pixels);return {e,p,meta,pixels,mem:()=>new Uint8Array(e.memory.buffer),view:()=>new DataView(e.memory.buffer)};
}
const server=await instantiate(),client=await instantiate();
server.id=server.e.gd_native_lane_server_create(4096,w*h,w,h,1,flags,cap,q);
client.id=client.e.gd_native_lane_client_create(4096,w*h,1,flags,2,0,0,cap,q,8,262144);
assert(server.id&&client.id);
function stream(from,to,lane){let pending=new Uint8Array();return ()=>{
 if(!pending.length){const n=from.e.gd_native_lane_drain(from.id,lane,from.p,4096);assert(n>=0);pending=from.mem().slice(from.p,from.p+n);}
 if(pending.length){to.mem().set(pending,to.p);const n=to.e.gd_native_lane_feed(to.id,lane,to.p,pending.length);assert(n>=0&&n<=pending.length);pending=pending.slice(n);}
};}
const c1=stream(client,server,0),c2=stream(server,client,0),p1=stream(client,server,1),p2=stream(server,client,1);
let previewBytes=0;
function datagrams(){
 for(let i=0;i<256;i++){
  const n=server.e.gd_native_lane_drain(server.id,2,server.p,q);assert(n>=0);
  if(!n)break;
  previewBytes+=n;client.mem().set(server.mem().slice(server.p,server.p+n),client.p);
  const got=client.e.gd_native_lane_feed(client.id,2,client.p,n);assert(got===0||got===n);
 }
}
function pump(pictures=true){c1();c2();if(pictures){datagrams();p1();p2();}server.e.gd_step();client.e.gd_step();}
function until(test,label,pictures=true){const deadline=Date.now()+15000;for(;;){const result=test();if(result)return result;assert.notEqual(client.e.gd_status(client.id),4,label);assert(Date.now()<deadline,label);pump(pictures);}}
function noisy(seed){let n=seed>>>0;const p=new Uint8Array(sz);for(let i=0;i<p.length;i+=4){n^=n<<13;n^=n>>>17;n^=n<<5;p[i]=n&255;p[i+1]=(n>>>8)&255;p[i+2]=(n>>>16)&255;p[i+3]=255;}return p;}
function push(p){server.mem().set(p,server.pixels);assert.equal(server.e.gd_publish_frame(server.id,server.pixels,p.length,w,h),0);}
function takePreview(){
 const s=client,n=s.e.gd_native_preview_copy(s.id,0,0,s.meta);
 if(n===0||n===-1)return null;
 assert.equal(n,-2);
 const count=s.view().getUint32(s.meta+16,true),length=s.view().getUint32(s.meta+20,true),reset=s.view().getUint32(s.meta+24,true);
 assert.equal(s.e.gd_native_preview_copy(s.id,s.p,Math.max(1,length),s.meta),1);
 const data=s.mem().slice(s.p,s.p+length),d=new DataView(data.buffer);
 let jpeg=0,clear=0,i=0;
 for(let j=0;j<count;j++){
  const code=d.getUint32(i+16,true),n=d.getUint32(i+20,true);i+=24;
  if(code===1){assert.deepEqual([...data.slice(i,i+2)],[255,216]);jpeg++}else{assert.equal(code,0);assert.equal(n,0);clear++}
  i+=n;
 }
 assert.equal(i,length);return {reset,jpeg,clear};
}
function next(){
 return until(()=>{
  const s=client,preview=takePreview();
  // A short raster query cannot consume the picture, and identifies tile
  // bytes/sequence before copying. Old exact/video API follows if absent.
  let n=s.e.gd_native_raster_copy(s.id,0,0,s.meta);
  if(n===-2){
   const required=s.view().getUint32(s.meta+20,true),tiles=s.view().getUint32(s.meta+16,true);
   assert(required>24&&required<=sz&&tiles>0);
   assert.equal(s.e.gd_native_raster_copy(s.id,s.pixels,required,s.meta),1);
   const data=s.mem().slice(s.pixels,s.pixels+required);
   assert.equal(new DataView(data.buffer).getUint32(16,true),1,'expected JPEG codec');
   assert.deepEqual([...data.subarray(24,26)],[255,216]);return {raster:true,data,preview};
  }
  n=s.e.gd_native_visual_copy_v3(s.id,s.pixels,sz,s.meta);
  if(n===1){assert.equal(s.view().getUint32(s.meta+8,true),1);return {raster:false,data:s.mem().slice(s.pixels,s.pixels+sz),preview};}
  assert(n===0||n===-1);return null;
 },'visual');
}
try{
 assert(!next().raster);
 push(noisy(1));
 until(()=>{assert.equal(server.e.gd_native_lane_info(server.id,1,server.meta),0);return server.view().getUint32(server.meta+4,true)>0;},'picture backlog',false);
 const overlay=until(()=>{datagrams();return takePreview()},'independent overlay',false);
 assert(overlay.jpeg>0&&previewBytes>0);
 for(let i=0;i<96;i++){
  assert.equal(client.e.gd_send_key(client.id,100+(i>>1),1-(i&1)),0);
  until(()=>server.e.gd_next_input(server.id,server.meta)===1,'control blocked',false);
  assert.equal(server.view().getUint32(server.meta+4,true),100+(i>>1));assert.equal(server.mem()[server.meta+8],1-(i&1));
 }
 const exact=next();assert(!exact.raster);assert(exact.preview.clear>0);assert.deepEqual(exact.data,noisy(1));
 console.log('PASS Go WASI separate control, JPEG overlay before picture, and reliable overlay clear');
}finally{
 for(const x of [server,client]){x.e.gd_close(x.id);x.e.gd_free(x.p);x.e.gd_free(x.meta);x.e.gd_free(x.pixels);}
}
