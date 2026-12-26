// Actual Go WASI reactors, verify negotiated P17 payload modes and exact BGRA.
import {WASI} from 'node:wasi';
import {readFile,open} from 'node:fs/promises';
import assert from 'node:assert/strict';
const mod=await WebAssembly.compile(await readFile(process.argv[2]));
const peerMod=process.argv[5]?await WebAssembly.compile(await readFile(process.argv[5])):mod;
const rank=process.argv[3]==="rank",text=process.argv[3]==="text",anchor=process.argv[3]==="anchor",ans=process.argv[3]==="ans";
const width=text?1024:640,height=text?640:384;
async function create(module){
 const wasi=new WASI({version:'preview1',args:[],env:{},preopens:{}});
 const inst=await WebAssembly.instantiate(module,wasi.getImportObject());wasi.initialize(inst);
 const e=inst.exports,p=e.gd_alloc(257),info=e.gd_alloc(24);
 return {e,p,info,mem:()=>new Uint8Array(e.memory.buffer),view:()=>new DataView(e.memory.buffer)};
}
const a=await create(mod),b=await create(peerMod);
a.id=a.e.gd_native_server_create(513,1000000,width,height,1,0);
b.id=b.e.gd_native_client_create(513,1000000,1,0);assert(a.id&&b.id);
const frame=new Uint8Array(width*height*4);
let rng=0x89abcdef;
function rnd(){rng^=rng<<13;rng^=rng>>>17;rng^=rng<<5;return rng>>>0;}
const colors=Array.from({length:32},()=>[rnd()&255,rnd()&255,rnd()&255,255]);
for(let i=0;i<frame.length;i+=4) {
 if(rank){
   const k=(i/16)%1300;frame[i+3]=255;
   if(i%16===0){frame[i]=k&255;frame[i+1]=k>>>8;frame[i+2]=(k*13)&255}
 }else if(text){
   const j=i/4,x=j%width,y=Math.floor(j/width);
   frame.set(x<30?[9,20,30,255]:[233,233,233,255],i);
   if(y%23>=5&&y%23<18&&x>=30&&x%18<9)frame.set([x%18*13,y%23*12,x%18*7,255],i)
 }else if(anchor){
   const j=i/4,x=j%width,y=Math.floor(j/width);
   frame.set([((x*x+y*3)&255),((x*y+17)&255),((x*11+y*7)&255),255],i);
 }else frame.set(colors[rnd()&31],i);
}
if(ans){
 const file=await open(process.argv[4]);const rgb=Buffer.alloc(1920*height*3);const result=await file.read(rgb,0,rgb.length,0);assert.equal(result.bytesRead,rgb.length);await file.close();
 for(let y=0;y<height;y++)for(let x=0;x<width;x++){
   let i=(y*1920+x)*3,j=(y*width+x)*4;
   frame.set([rgb[i+2],rgb[i+1],rgb[i],255],j)
 }
}
const src=a.e.gd_alloc(frame.length),dst=b.e.gd_alloc(frame.length);assert(src&&dst);
const outbound=[];
function channel(from,to,record=false){
 let pending=new Uint8Array();
 return ()=>{
  if(!pending.length){const n=from.e.gd_drain(from.id,from.p,257);assert(n>=0);pending=from.mem().slice(from.p,from.p+n);if(record&&n)outbound.push(Buffer.from(pending));}
  if(pending.length){to.mem().set(pending,to.p);const n=to.e.gd_feed(to.id,to.p,pending.length);assert(n>=0&&n<=pending.length);pending=pending.slice(n);}
 }
}
const ab=channel(a,b,true),ba=channel(b,a);
function pump(){ab();ba();a.e.gd_step();b.e.gd_step();}
function seq(){assert.equal(b.e.gd_frame_info(b.id,b.info),0);return b.view().getBigUint64(b.info+16,true);}
function publish(pix){const old=seq();a.mem().set(pix,src);assert.equal(a.e.gd_publish_frame(a.id,src,pix.length,width,height),0);const start=Date.now();while(seq()<=old){pump();assert(Date.now()-start<20000,'frame timeout');}
 assert.equal(b.e.gd_frame_copy_snapshot(b.id,dst,pix.length,b.info),pix.length);
 assert.deepEqual(b.mem().slice(dst,dst+pix.length),pix);
}
publish(frame);
if(anchor){
 function withPanel(start){
    const pix=frame.slice();
    for(let y=0;y<240;y++)for(let x=0;x<360;x++)pix.set([(x*x+y*17+93)&255,(x*y+43)&255,(y*11+x*5+101)&255,255],((64+y)*width+start+x)*4);
    return pix;
 }
 publish(withPanel(64));publish(withPanel(96));
}else{
 const changed=frame.slice();
 for(let i=7;i<width*height;i+=97)changed[i*4]^=255;
 publish(changed);
}
const wire=Buffer.concat(outbound),modes=[];
for(let at=0;at+12<=wire.length;){
 const kind=wire[at],n=wire.readUInt32BE(at+8),start=at+12,end=start+n;
 if(end>wire.length)break;
 if(kind===2&&n>=32&&wire[start]===1){
  const count=wire.readUInt16BE(start+24);
  let p=start+28;
  for(let i=0;i<count&&p+16<=end-4;i++){modes.push(wire[p+8]);p+=16+wire.readUInt32BE(p+12);}
 }
 at=end;
}

assert(modes.includes(anchor?8:text?9:ans?10:rank?7:6),'expected negotiated codec mode on actual WASI wire: '+[...new Set(modes)]);
if(!anchor&&!ans)assert(modes.includes(5)||modes.includes(1),'expected exact delta mode on real WASI wire');
a.e.gd_close(a.id);b.e.gd_close(b.id);
console.log('PASS WASI native codec modes: '+[...new Set(modes)].join(',')+'; '+(anchor?'retained anchor':text?'text atlas':ans?'residual ANS':rank?'rank palette':'palette')+' exact pixel decode on fragmented byte stream');
