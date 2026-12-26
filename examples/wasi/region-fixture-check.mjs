// Reproduce the region peer's exact background, including old ROI pixels
// underneath a separate lossy overlay. No real desktop data is involved.
import assert from 'node:assert/strict';
export const width=640,height=384,roi={x:128,y:96,width:320,height:192};
export function expected(seq,region,rich=false) {
 const result=Buffer.alloc(width*height*4);
 for(let y=0;y<height;y++)for(let x=0;x<width;x++){
  let p=[35,26,20,255];
  if(y<48)p=[57,41,31,255];
  else if(x<96)p=[46,35,26,255];
  else if(x>470&&y>96&&y<288)p=[70,54,38,255];
  else if(x>=128&&x<448&&y>=96&&y<288){
   const xx=x-128,yy=y-96;
   if(seq===1||region)p=[20,25,30,255];
   else if(rich){
    const sx=(xx+seq*8)%320;
    let z=(Math.imul(sx,0x9e3779b9)^Math.imul(yy,0x85ebca6b))>>>0;
    z=(z^(z>>>16))>>>0;z=Math.imul(z,0x7feb352d)>>>0;z=(z^(z>>>15))>>>0;z=Math.imul(z,0x846ca68b)>>>0;z=(z^(z>>>16))>>>0;
    const v=z&127;p=[v+sx%128,v+(yy*2)%128,v+(Math.floor(sx/2)+Math.floor(yy/3))%128,255]
   }else p=[((xx+seq*19)^yy)&255,(yy*2+seq*31)&255,(Math.floor(xx/2)+Math.floor(yy/3)+seq*15)&255,255];
  }
  if(x>=16&&x<32&&y>=12&&y<28)p=[seq*60,240-seq*40,50,255];
  if(x>=16&&x<80&&y>=72&&y<320&&y%32<8)p=[94,74,59,255];
  if(x>=480&&x<600&&y>=112&&y<270&&y%24<6)p=[153,130,92,255];
  result.set(p,(y*width+x)*4);
 }
 return result;
}
export function verifyBackground(bgra,seq,region,rich=false){assert.equal(Buffer.compare(Buffer.from(bgra),expected(seq,region,rich)),0,"exact background mismatch")}
