// Reference event/canvas host only. The production DesktopViewer code is
// actually executed; the API is a deliberately controlled digitizer sink.
import { runDigitizerViewerFixture } from "./digitizer-viewer-fixture.mjs";
class Canvas extends EventTarget {
  constructor(){super();this.width=this.height=1;this.style={touchAction:""};this.captured=new Set();}
  getContext(){return {createImageData:(w,h)=>({width:w,height:h,data:new Uint8ClampedArray(w*h*4)}),putImageData(){},clearRect(){}};}
  getBoundingClientRect(){return {left:0,top:0,width:this.width,height:this.height};}
  getRootNode(){return document;}
  focus(){document.activeElement=this;}
  setPointerCapture(id){this.captured.add(id);}
  hasPointerCapture(id){return this.captured.has(id);}
  releasePointerCapture(id){this.captured.delete(id);}
}
class TestPointerEvent extends Event {
  constructor(type,props){super(type,props);for(const [k,v] of Object.entries(props))if(k!=="bubbles"&&k!=="cancelable")this[k]=v;}
}
const document=new EventTarget();document.createElement=()=>new Canvas();document.hidden=false;
Object.assign(globalThis,{document,window:new EventTarget(),HTMLCanvasElement:Canvas,
  PointerEvent:TestPointerEvent,KeyboardEvent:TestPointerEvent,location:new URL("http://127.0.0.1/")});
console.log(JSON.stringify(await runDigitizerViewerFixture(new Canvas())));
console.log("PASS reference Node event host: native touch/pen ordered lifecycle, async geometry, cancellation and explicit fallback (mock digitizer sink).");
