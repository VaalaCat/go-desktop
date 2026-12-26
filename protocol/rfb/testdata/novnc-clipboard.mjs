// Test-only noVNC 1.7 real clipboard message handler/encoder over RFB stdio.
// Minimal browser globals only permit importing the unchanged package; no
// DOM/canvas rendering is asserted by this fixture.
import {pathToFileURL} from 'node:url';
globalThis.window={addEventListener(){},removeEventListener(){},devicePixelRatio:1};
globalThis.document={documentElement:{},createElement(){return {style:{},appendChild(){},parentNode:{removeChild(){}},offsetWidth:1}},body:{appendChild(){}}};
globalThis.MutationObserver=class{observe(){}};
const {default:RFB}=await import(pathToFileURL(process.argv[2]+'/core/rfb.js').href);
const reader=process.stdin[Symbol.asyncIterator]();
let pending=Buffer.alloc(0);
async function exact(n){
    while(pending.length<n){let {value,done}=await reader.next();if(done)throw Error('unexpected RFB EOF');pending=Buffer.concat([pending,value]);}
    const b=pending.subarray(0,n);pending=pending.subarray(n);return b;
}
function write(b){process.stdout.write(Buffer.from(b));}
if((await exact(12)).toString()!=='RFB 003.008\n')throw Error('RFB version');
write(Buffer.from('RFB 003.008\n'));console.error("version");
const types=await exact(1), sec=await exact(types[0]);
if(!sec.includes(1))throw Error('test server None unavailable');
write([1]);console.error("security types");if((await exact(4)).readUInt32BE()!==0)throw Error('security result');
write([1]);const init=await exact(24);await exact(init.readUInt32BE(20));
console.error("server init");const enc=Buffer.alloc(12);enc[0]=2;enc.writeUInt16BE(2,2);enc.writeUInt32BE(0xc0a1e5ce,4);enc.writeUInt32BE(0,8);write(enc);
let output=[],receive=Buffer.alloc(0),at=0,initial=false,confirmed=false;
const sock={
  sQpush8(n){output.push(n&255)},sQpush32(n){for(const shift of [24,16,8,0])output.push(n>>>shift&255)},
  sQpushBytes(a){for(const n of a)output.push(n)},flush(){write(output);output=[]},
  rQwait(_label,n){return receive.length-at<n},
  rQshift32(){const n=receive.readUInt32BE(at);at+=4;return n},
  rQskipBytes(n){at+=n},rQshiftBytes(n){const a=receive.subarray(at,at+n);at+=n;return a},
  rQshiftStr(n){return this.rQshiftBytes(n).toString('latin1')}
};
const viewer={
  _sock:sock,_viewOnly:false,_rfbConnectionState:'connected',
  _clipboardServerCapabilitiesActions:{},_clipboardServerCapabilitiesFormats:{},_clipboardText:null,
  _fail(msg){throw Error(msg)},
  dispatchEvent(ev){
    if(ev.type!=='clipboard')return;console.error("clipboard",ev.detail.text);
    if(!initial){
      if(ev.detail.text!=='服务端 noVNC 中文😀\n第二行')throw Error('unexpected native clipboard: '+ev.detail.text);
      initial=true;
      RFB.prototype.clipboardPasteFrom.call(this,'noVNC 客户端🦉\n返回');
    }else if(ev.detail.text==='Go 确认双向'){confirmed=true;}
  }
};
for(let i=0;i<20&&!confirmed;i++){
  const type=await exact(1);
  if(type[0]!==3)throw Error('unexpected server message '+type[0]);
  const head=await exact(7),n=Math.abs(head.readInt32BE(3));
  if(n>1<<20)throw Error('oversized fixture clipboard');
  receive=Buffer.concat([head,await exact(n)]);at=0;console.error("cuttext",receive.readUInt32BE(7).toString(16));
  if(!RFB.prototype._handleServerCutText.call(viewer)||at!==receive.length)throw Error('cuttext parser did not consume message');
}
if(!initial||!confirmed)throw Error('missing noVNC clipboard confirmation');
process.stderr.write('Actual noVNC clipboard parser and Z_FULL_FLUSH encoder verified Unicode both directions\n');
process.exit(0);
