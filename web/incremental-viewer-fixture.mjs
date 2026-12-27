// Shared real-WASM viewer exercise: actual Canvas in Chromium, pixel-reference
// Canvas in the Node-only renderer fixture. No dependency on Playwright here.
export async function runIncrementalFixture({protocol,incremental}) {
      const {DesktopViewer,loadGoDesktop}=await import('./desktop-viewer.js');
      const a=await loadGoDesktop();
      if(typeof a.copyFrameDelta!=='function')throw Error('incremental ABI missing');
      const canvas=document.querySelector('#screen');
      const viewer=new DesktopViewer({canvas});
      const api=Object.create(a);
      if(!incremental)api.copyFrameDelta=undefined;
      const method=incremental?'copyFrameDelta':'copyFrameSnapshot';
      let bindingMs=0;
      api[method]=(...args)=>{const t=performance.now();try{return a[method](...args);}finally{bindingMs+=performance.now()-t;}};
      const original=CanvasRenderingContext2D.prototype.putImageData;
      let canvasBytes=0,canvasRects=0,canvasMs=0;
      CanvasRenderingContext2D.prototype.putImageData=function(tile,...args){
        const t=performance.now();const r=original.call(this,tile,...args);
        if(this.canvas===canvas){canvasBytes+=tile.data.byteLength;canvasRects++;canvasMs+=performance.now()-t;}
        return r;
      };
      const width=1920,height=1080;
      const server=protocol==='rfb'?a.createServerWithOptions(262144,width*height,width,height,true,0):a.createNativeServer(262144,width*height,width,height,true,0);
      if(!server)throw Error('server creation');
      const paint=(p,w,r,b,g,red)=>{for(let y=r[1];y<r[1]+r[3];y++)for(let x=r[0];x<r[0]+r[2];x++){const i=(y*w+x)*4;p[i]=b;p[i+1]=g;p[i+2]=red;p[i+3]=255;}};
      let p=new Uint8Array(width*height*4);
      // Distinct synthetic screen regions, not a screenshot of a real user desktop.
      paint(p,width,[0,0,width,height],46,35,25);
      paint(p,width,[70,80,1780,140],104,82,50);
      paint(p,width,[70,270,650,730],89,65,38);
      paint(p,width,[760,270,1090,730],73,53,30);
      for(let k=0;k<10;k++)paint(p,width,[810,320+k*54,950-(k%4)*93,18],160,180,198);
      if(a.publishFrame(server,p,width,height)!==0)throw Error('publish initial');
      let sock,timer,queued=[],buffered=0;
      function socketFactory(){
        const socket={readyState:1,binaryType:'arraybuffer',get bufferedAmount(){return buffered;},send(bytes){const b=bytes.slice();queued.push(b);buffered+=b.length;},close(){this.readyState=3;clearInterval(timer);}};
        const scratch=new Uint8Array(65536);
        timer=setInterval(()=>{
          for(let i=0;i<16&&queued.length;i++){const b=queued[0],n=a.feed(server,b);if(n<0)throw Error('feed');buffered-=n;if(n===b.length)queued.shift();else{queued[0]=b.subarray(n);break;}}
          for(let i=0;i<16;i++){const n=a.drain(server,scratch);if(n<0)throw Error('drain');if(!n)break;socket.onmessage?.({data:scratch.slice(0,n).buffer});}
        },2);sock=socket;return socket;
      }
      async function until(check){const deadline=performance.now()+25000;while(!check()){if(viewer.state.phase==='error')throw Error(viewer.state.error?.message);if(performance.now()>deadline)throw Error('timeout '+JSON.stringify(viewer.getStats()));await new Promise(r=>setTimeout(r,10));}}
      function exact(w,h){const actual=canvas.getContext('2d').getImageData(0,0,w,h).data;if(actual.length!==p.length)throw Error('pixel size');for(let i=0;i<p.length;i+=4)if(actual[i]!==p[i+2]||actual[i+1]!==p[i+1]||actual[i+2]!==p[i]||actual[i+3]!==255)throw Error('pixel mismatch at '+i);}
      try {
        await viewer.start({api,protocol,allowTrustedNone:true,maxPixels:width*height,socketFactory});
        await until(()=>viewer.getStats().sequence>0);exact(width,height);
        const before={...viewer.getStats(),canvasBytes,canvasRects,bindingMs,canvasMs};
        for(let k=0;k<12;k++){
          const seq=viewer.getStats().sequence;
          // Same 100x100 changing region and independent second tile.
          paint(p,width,[120,400,100,100],63+k,75+k,100+k);
          paint(p,width,[1650,800,24,24],200-k,84+k,90+k);
          if(a.publishFrame(server,p,width,height)!==0)throw Error('publish delta');
          await until(()=>viewer.getStats().sequence>seq);exact(width,height);
        }
        const final={...viewer.getStats(),canvasBytes,canvasRects,bindingMs,canvasMs};
        const diff=Object.fromEntries(['pixelBytes','pixelRects','fullFrames','canvasBytes','canvasRects','bindingMs','canvasMs'].map(k=>[k,final[k]-before[k]]));
        if(diff.pixelBytes!==diff.canvasBytes||diff.pixelRects!==diff.canvasRects)throw Error('copy/submission metrics diverged');
        if(incremental){if(diff.fullFrames!==0||diff.pixelBytes>=width*height*4*12/4)throw Error('not incremental '+JSON.stringify(diff));}
        else if(diff.fullFrames!==12||diff.pixelBytes!==width*height*4*12)throw Error('legacy full path mismatch');
        const staticSeq=viewer.getStats().sequence;
        if(a.publishFrame(server,p,width,height)!==0)throw Error('republish unchanged');
        await new Promise(r=>setTimeout(r,100));
        if(viewer.getStats().sequence!==staticSeq)throw Error('unchanged frame advanced');
        // Shrink and force a full frame: no stale pixels from old dimensions.
        p=new Uint8Array(1280*720*4);paint(p,1280,[0,0,1280,720],33,56,79);paint(p,1280,[90,110,400,160],12,145,200);paint(p,1280,[570,80,630,560],83,142,173);
        let firstResize;
        function trackResize() {
          const stats=viewer.getStats();
          if(stats.width===1280 && stats.height===720 && !firstResize) firstResize=stats;
        }
        viewer.addEventListener('frame',trackResize);
        const beforeResize=viewer.getStats().fullFrames;
        if(a.publishFrame(server,p,1280,720)!==0)throw Error('resize publish');
        await until(()=>firstResize);exact(1280,720);
        viewer.removeEventListener('frame',trackResize);
        if(firstResize.fullFrames<beforeResize+1)throw Error('resize did not force full repaint');
        return {protocol,incremental,updates:12,...diff,resizeVerified:true};
      } finally {viewer.destroy();sock?.close();clearInterval(timer);a.close(server);CanvasRenderingContext2D.prototype.putImageData=original;}
}
