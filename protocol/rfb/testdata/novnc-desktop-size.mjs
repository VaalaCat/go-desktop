// Test-only transport harness for unchanged noVNC's ExtendedDesktopSize
// parser and SetDesktopSize encoder. No claim of DOM/canvas rendering.
import {pathToFileURL} from 'node:url';
globalThis.window={addEventListener(){},removeEventListener(){},devicePixelRatio:1};
globalThis.document={documentElement:{},createElement(){return {style:{},appendChild(){},parentNode:{removeChild(){}},offsetWidth:1}},body:{appendChild(){}}};
globalThis.MutationObserver=class{observe(){}};
const {default:RFB}=await import(pathToFileURL(process.argv[2]+'/core/rfb.js').href);
const reader=process.stdin[Symbol.asyncIterator]();
let pending=Buffer.alloc(0);
async function exact(n){
  while(pending.length<n){const {value,done}=await reader.next();if(done)throw Error('unexpected RFB EOF');pending=Buffer.concat([pending,value]);}
  const b=pending.subarray(0,n);pending=pending.subarray(n);return b;
}
const write=b=>process.stdout.write(Buffer.from(b));
if((await exact(12)).toString()!=='RFB 003.008\n')throw Error('RFB version');
write(Buffer.from('RFB 003.008\n'));
const types=await exact(1),sec=await exact(types[0]);if(!sec.includes(1))throw Error('None unavailable');
write([1]);if((await exact(4)).readUInt32BE()!==0)throw Error('security result');
write([1]);const init=await exact(24);await exact(init.readUInt32BE(20));
const oldW=init.readUInt16BE(0),oldH=init.readUInt16BE(2);
if(oldW!==64||oldH!==40)throw Error('wrong fixture dimensions');
const enc=Buffer.alloc(16);enc[0]=2;enc.writeUInt16BE(3,2);enc.writeInt32BE(-308,4);enc.writeInt32BE(-223,8);enc.writeInt32BE(0,12);write(enc);
let output=[],receive=Buffer.alloc(0),at=0;
const sock={
  sQpush8(n){output.push(n&255)},
  sQpush16(n){output.push(n>>>8&255,n&255)},
  sQpush32(n){for(const shift of [24,16,8,0])output.push(n>>>shift&255)},
  flush(){write(output);output=[]},
  rQwait(_label,n){return receive.length-at<n},
  rQpeek8(){return receive[at]},
  rQshift32(){const n=receive.readUInt32BE(at);at+=4;return n},
  rQskipBytes(n){at+=n},
};
const viewer={
  _sock:sock,_viewOnly:false,_resizeSession:true,_supportsSetDesktopSize:false,
  _pendingRemoteResize:false,_lastResize:0,_fbWidth:oldW,_fbHeight:oldH,
  _screenSize(){return {w:72,h:48}},
  _resize(w,h){this._fbWidth=w;this._fbHeight=h},
  _requestRemoteResize:RFB.prototype._requestRemoteResize,
};
RFB.messages.fbUpdateRequest(sock,false,0,0,oldW,oldH);
let success=false,fullNew=false,denied=false;
for(let i=0;i<12&&!denied;i++){
  const head=await exact(4);if(head[0]!==0)throw Error('unexpected server message '+head[0]);
  const n=head.readUInt16BE(2);
  for(let j=0;j<n;j++){
    const rect=await exact(12);
    viewer._FBU={x:rect.readUInt16BE(0),y:rect.readUInt16BE(2),width:rect.readUInt16BE(4),height:rect.readUInt16BE(6),encoding:rect.readInt32BE(8)};
    const f=viewer._FBU;
    if(f.encoding===-308){
      const prefix=await exact(4);receive=Buffer.concat([prefix,await exact(prefix[0]*16)]);at=0;
      if(!RFB.prototype._handleExtendedDesktopSize.call(viewer)||at!==receive.length)throw Error('noVNC parser did not consume EDS');
      if(f.x===0){if(!viewer._supportsSetDesktopSize||!viewer._pendingRemoteResize)throw Error('noVNC did not automatically request remote resize');}
      if(f.x===1&&f.y===0){
        if(viewer._fbWidth!==72||viewer._fbHeight!==48||viewer._pendingRemoteResize)throw Error('noVNC success dimensions');
        success=true;
        RFB.messages.fbUpdateRequest(sock,true,0,0,72,48);
      }
      if(f.x===1&&f.y===3){
        if(viewer._fbWidth!==72||viewer._fbHeight!==48||viewer._pendingRemoteResize)throw Error('noVNC failure modified dimensions');
        denied=true;
      }
    }else if(f.encoding===0){
      await exact(f.width*f.height*4);
      if(success&&f.width===72&&f.height===48){
        fullNew=true;viewer._pendingRemoteResize=true;
        RFB.messages.setDesktopSize(sock,80,50,viewer._screenID,viewer._screenFlags);
      }
    }else throw Error('unexpected encoding '+f.encoding);
  }
}
if(!success||!fullNew||!denied)throw Error('missing noVNC resize outcome');
process.stderr.write('PASS actual unchanged noVNC ExtendedDesktopSize parser and SetDesktopSize encoder: 64x40 -> 72x48, success + invalid native mode rejection\n');
process.exit(0);
