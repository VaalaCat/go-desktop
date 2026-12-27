// Run the real default viewer with real Go WASM and a minimal pixel-reference
// Canvas implementation in Node. Useful when Chromium is not installed.
// Does NOT validate browser performance, GPU upload, or browser screenshots.
import {readFile} from 'node:fs/promises';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
import {runIncrementalFixture} from './incremental-viewer-fixture.mjs';
class ReferenceImageData {
  constructor(data,width,height){if(data.length!==width*height*4)throw Error('image layout');Object.assign(this,{data,width,height});}
}
class ReferenceCanvasRenderingContext2D {
  constructor(canvas){this.canvas=canvas;}
  createImageData(w,h){return new ReferenceImageData(new Uint8ClampedArray(w*h*4),w,h);}
  putImageData(tile,x,y){
    if(x<0||y<0||x+tile.width>this.canvas.width||y+tile.height>this.canvas.height)throw Error('out-of-bounds Canvas upload');
    for(let row=0;row<tile.height;row++){const n=tile.width*4,from=row*n,to=((y+row)*this.canvas.width+x)*4;this.canvas.pixels.set(tile.data.subarray(from,from+n),to);}
  }
  getImageData(x,y,w,h){if(x||y||w!==this.canvas.width||h!==this.canvas.height)throw Error('fixture only reads whole Canvas');return new ReferenceImageData(this.canvas.pixels.slice(),w,h);}
}
class ReferenceCanvas extends EventTarget {
  #w=1;#h=1;
  constructor(){super();this.pixels=new Uint8ClampedArray(4);this.ctx=new ReferenceCanvasRenderingContext2D(this);}
  get width(){return this.#w;} set width(v){this.#w=v;this.pixels=new Uint8ClampedArray(this.#w*this.#h*4);}
  get height(){return this.#h;} set height(v){this.#h=v;this.pixels=new Uint8ClampedArray(this.#w*this.#h*4);}
  getContext(){return this.ctx;}
}
const canvas=new ReferenceCanvas();
const document=new EventTarget();document.createElement=()=>new ReferenceCanvas();document.querySelector=()=>canvas;
Object.assign(globalThis,{ImageData:ReferenceImageData,HTMLCanvasElement:ReferenceCanvas,CanvasRenderingContext2D:ReferenceCanvasRenderingContext2D,window:new EventTarget(),document,location:new URL('http://127.0.0.1/')});
await import(pathToFileURL(resolve(process.argv[3]??'wasm_exec.js')).href);
const go=new Go();const {instance}=await WebAssembly.instantiate(await readFile(process.argv[2]??'go-desktop-browser.wasm'),go.importObject);await new Promise((resolve,reject)=>{
    globalThis.__goDesktopReady=()=>{delete globalThis.__goDesktopReady;resolve();};
    void go.run(instance).then(()=>reject(Error('Go WASM exited before readiness')),reject);
  });
for(const protocol of ['rfb','native'])for(const incremental of [false,true]){
  const result=await runIncrementalFixture({protocol,incremental});
  // Timing of a reference Canvas is not browser performance evidence.
  delete result.canvasMs;delete result.bindingMs;
  console.log(JSON.stringify(result));
}
console.log('PASS real default viewer and JS/WASM using reference Canvas pixel sink (not Chromium): 48 sparse updates, exact RGBA, static suppression, resize fallback.');process.exit(0);
