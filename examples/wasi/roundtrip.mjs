import { WASI } from 'node:wasi';
import { readFile } from 'node:fs/promises';
import assert from 'node:assert/strict';
const mod=await WebAssembly.compile(await readFile(process.argv[2]??'go-desktop-wasi.wasm'));
async function instantiate(){const wasi=new WASI({version:'preview1',args:[],env:{},preopens:{}});const inst=await WebAssembly.instantiate(mod,wasi.getImportObject());wasi.initialize(inst);const e=inst.exports;assert.equal(e.gd_abi_version(),1);const p=e.gd_alloc(64),info=e.gd_alloc(24);assert(p&&info);return {e,p,info,mem:()=>new Uint8Array(e.memory.buffer),view:()=>new DataView(e.memory.buffer)};}
const a=await instantiate(), b=await instantiate();a.id=a.e.gd_server_create_with_options(83,100000,79,52,1,3);b.id=b.e.gd_client_create_with_options(101,100000,1,7);assert(a.id&&b.id);
const width=79,height=52,frame=new Uint8Array(width*height*4);for(let i=0;i<frame.length;i+=4){frame[i]=i%127;frame[i+1]=i%73;frame[i+2]=i%53;frame[i+3]=255;}const src=a.e.gd_alloc(frame.length),dst=b.e.gd_alloc(frame.length);assert(src&&dst);a.mem().set(frame,src);assert.equal(a.e.gd_publish_frame(a.id,src,frame.length,width,height),0);
function channel(from,to){let pending=new Uint8Array();return ()=>{if(pending.length===0){const n=from.e.gd_drain(from.id,from.p,37);assert(n>=0);pending=from.mem().slice(from.p,from.p+n);}if(pending.length){to.mem().set(pending,to.p);const n=to.e.gd_feed(to.id,to.p,pending.length);assert(n>=0&&n<=pending.length);pending=pending.slice(n);}};}
const ab=channel(a,b),ba=channel(b,a);function pump(){ab();ba();a.e.gd_step();b.e.gd_step();}
function until(fn,label){const start=Date.now();while(!fn()){pump();assert(Date.now()-start<10000,label);}}
until(()=>{assert.equal(b.e.gd_frame_info(b.id,b.info),0);return b.view().getBigUint64(b.info+16,true)>0n;},'no frame');assert.equal(b.view().getUint32(b.info,true),width);assert.equal(b.view().getUint32(b.info+4,true),height);assert.equal(b.e.gd_frame_copy_snapshot(b.id,dst,frame.length,b.info),frame.length);assert.deepEqual(b.mem().slice(dst,dst+frame.length),frame);
assert.equal(b.e.gd_send_key(b.id,97,1),0);assert.equal(b.e.gd_send_key(b.id,97,0),0);
for(let down of [1,0]){until(()=>a.e.gd_next_input(a.id,a.info)===1,'no key');assert.equal(a.view().getUint32(a.info,true),1);assert.equal(a.view().getUint32(a.info+4,true),97);assert.equal(a.mem()[a.info+8],down);}
assert.equal(b.e.gd_send_pointer(b.id,17,23,1),0);until(()=>a.e.gd_next_input(a.id,a.info)===1,'no pointer');assert.equal(a.view().getUint32(a.info,true),2);assert.equal(a.view().getUint32(a.info+12,true),17);assert.equal(a.view().getUint32(a.info+16,true),23);assert.equal(a.mem()[a.info+9],1);
const clip=new TextEncoder().encode('go-desktop 中文');b.mem().set(clip,b.p);assert.equal(b.e.gd_send_clipboard(b.id,b.p,clip.length),0);until(()=>a.e.gd_next_input(a.id,a.info)===1,'no clipboard');assert.equal(a.view().getUint32(a.info,true),3);assert.equal(a.view().getUint32(a.info+20,true),clip.length);assert.equal(a.e.gd_input_text_copy(a.id,a.p,64),clip.length);assert.deepEqual(a.mem().slice(a.p,a.p+clip.length),clip);
const cursor=new Uint8Array([255,0,0,255,0,255,0,255,0,0,255,255,255,255,255,0]), cursorInfo=b.e.gd_alloc(40),clipMeta=b.e.gd_alloc(16);assert(cursorInfo&&clipMeta);
const beforeMetaSeq=b.view().getBigUint64(b.info+16,true);a.mem().set(cursor,a.p);
assert.equal(a.e.gd_publish_cursor(a.id,a.p,cursor.length,2,2,17,23,1,1,1),0);
until(()=>b.e.gd_cursor_info(b.id,cursorInfo)===1&&b.mem()[cursorInfo+28]===1&&b.view().getUint32(cursorInfo+12,true)===17,'no cursor');
assert.equal(b.e.gd_cursor_copy_snapshot(b.id,b.p,64,cursorInfo),16);assert.equal(b.view().getUint32(cursorInfo+20,true),1);assert.equal(b.mem()[b.p],255);assert.equal(b.mem()[b.p+15],0);
const cursorID=b.view().getBigUint64(cursorInfo+32,true);assert.equal(a.e.gd_publish_cursor(a.id,0,0,0,0,20,24,0,0,1),0);
until(()=>b.e.gd_cursor_info(b.id,cursorInfo)===1&&b.view().getUint32(cursorInfo+12,true)===20,'cursor not moved');assert.equal(b.view().getBigUint64(cursorInfo+32,true),cursorID);
const remote=new TextEncoder().encode('remote 中文');a.mem().set(remote,a.p);assert.equal(a.e.gd_publish_clipboard(a.id,a.p,remote.length),0);
until(()=>b.e.gd_clipboard_copy_snapshot(b.id,b.p,64,clipMeta)===remote.length,'no clipboard push');assert.deepEqual(b.mem().slice(b.p,b.p+remote.length),remote);
b.e.gd_frame_info(b.id,b.info);assert.equal(b.view().getBigUint64(b.info+16,true),beforeMetaSeq);
b.e.gd_free(cursorInfo);b.e.gd_free(clipMeta);
const oldSeq=b.view().getBigUint64(b.info+16,true);const changed=frame.slice(0,65*height*4);changed[0]^=255;a.mem().set(changed,src);assert.equal(a.e.gd_publish_frame(a.id,src,changed.length,65,height),0);until(()=>{b.e.gd_frame_info(b.id,b.info);return b.view().getUint32(b.info,true)===65&&b.view().getBigUint64(b.info+16,true)>oldSeq;},'no resized frame');assert.equal(b.e.gd_frame_copy_snapshot(b.id,dst,frame.length,b.info),changed.length);assert.deepEqual(b.mem().slice(dst,dst+changed.length),changed);
assert.equal(b.e.gd_feed(b.id,123,5),-1);assert.equal(b.e.gd_drain(b.id,b.p,65),-1);
for(const s of [a,b]){s.e.gd_close(s.id);s.e.gd_free(s.p);s.e.gd_free(s.info);}a.e.gd_free(src);b.e.gd_free(dst);
console.log('PASS: two actual Go WASI reactors, host-owned 37-byte fragmented transport, pixel-perfect frame/resize, key, pointer, bidirectional clipboard, independent cursor, metadata-only sequence unchanged, invalid buffer guards.');
