// Decode real Tight payloads using external noVNC 1.7's actual decoder,
// with a mocked transport queue and exact RGBA target display. This tests
// codec interoperability, not browser rendering or connection UI.
import {readFileSync} from 'node:fs';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
import assert from 'node:assert/strict';
const [noVNC, fixture] = process.argv.slice(2);
if (!noVNC || !fixture) throw new Error('provide noVNC root and fixture directory');
globalThis.window={console,Error};
const Decoder = (await import(pathToFileURL(resolve(noVNC,'core/decoders/tight.js')).href)).default;
const dec=new Decoder(),W=640,H=360;
const pixels=new Uint8Array(W*H*4);
const display={
  fillRect(x,y,w,h,c){for(let j=y;j<y+h;j++)for(let i=x;i<x+w;i++)pixels.set([c[0],c[1],c[2],255],(j*W+i)*4);},
  blitImage(x,y,w,h,data,offset){for(let j=0;j<h;j++)pixels.set(data.subarray(offset+j*w*4,offset+(j+1)*w*4),((y+j)*W+x)*4);},
};
for(let i=0;i<10;i++){
  const wire=readFileSync(resolve(fixture,i+'.wire')),want=readFileSync(resolve(fixture,i+'.rgba'));
  let pos=0;
  const sock={
    rQwait(_name,n){return pos+n>wire.length;},
    rQshift8(){return wire[pos++];},
    rQpeek8(){return wire[pos];},
    rQskipBytes(n){pos+=n;},
    rQshiftBytes(n){let v=wire.subarray(pos,pos+n);pos+=n;return v;},
    rQshiftTo(dst,n){dst.set(wire.subarray(pos,pos+n));pos+=n;},
  };
  assert.equal(dec.decodeRect(0,0,W,H,sock,display,24),true);
  assert.equal(pos,wire.length);
  assert.deepEqual(Buffer.from(pixels),want);
  console.log('PASS noVNC Tight '+i+' control '+(wire[0]>>4)+' '+wire.length+' wire bytes, exact RGBA');
}
