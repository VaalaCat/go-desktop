import { createRequire } from 'node:module';
import { mkdtemp, readFile, writeFile, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { execFileSync } from 'node:child_process';
const require = createRequire(import.meta.url);
const { chromium } = require(process.env.PLAYWRIGHT_PACKAGE || 'playwright');
const root = fileURLToPath(new URL('../../../..', import.meta.url));
const dir = await mkdtemp(join(tmpdir(),'godesktop-webcodec-'));
let browser;
try {
  const env={...process.env, GOOS:'js', GOARCH:'wasm', CGO_ENABLED:'0'};
  const wasm=join(dir,'check.wasm');
  execFileSync('go',['build','-o',wasm,'./codec/video/webcodec/testdata/check'],{cwd:root,env,stdio:'inherit'});
  const goroot=execFileSync('go',['env','GOROOT'],{encoding:'utf8'}).trim();
  const glue=await readFile(join(goroot,'lib/wasm/wasm_exec.js'),'utf8');
  const as64=async path=>(await readFile(path)).toString('base64');
  // file:// is a local secure context in Chromium; inline assets avoid all
  // HTTP servers/network access, no browser app/device access.
  const vp8=await as64(join(root,'protocol/scrcpy/testdata/source.vp8.ivf'));
  const vp9=await as64(join(root,'protocol/scrcpy/testdata/source.vp9.ivf'));
  const h264=await as64(join(root,'protocol/scrcpy/testdata/source.h264'));
  const h265=await as64(join(root,'protocol/scrcpy/testdata/source.h265'));
  const av1=await as64(join(root,'protocol/scrcpy/testdata/source.av1'));
  const bin=await as64(wasm);
  const html=`<!doctype html><meta charset=utf-8><title>go-desktop WebCodecs</title>
  <style>body{background:#171c25;color:white;font:18px sans-serif;padding:32px}main{display:grid;grid-template-columns:1fr 1fr;gap:20px}canvas{width:320px;height:192px;image-rendering:auto}section{background:#292f3a;padding:12px}</style>
  <h1>go-desktop · native video SDK</h1><p id=status>Running actual WebCodecs…</p><main>
  <section>VP8 fixture<br><canvas id=vp8></canvas></section><section>VP8 encoded roundtrip<br><canvas id=vp8round></canvas></section>
  <section>VP9 fixture<br><canvas id=vp9></canvas></section><section>VP9 encoded roundtrip<br><canvas id=vp9round></canvas></section>
  <section>H.264 fixture<br><canvas id=h264></canvas></section><section>H.264 roundtrip<br><canvas id=h264round></canvas></section>
  <section>AV1 fixture<br><canvas id=av1></canvas></section><section>AV1 roundtrip<br><canvas id=av1round></canvas></section>
  <section>HEVC fixture (if supported)<br><canvas id=h265></canvas></section><section>HEVC roundtrip (if supported)<br><canvas id=h265round></canvas></section>
  </main><script>${glue}</script><script>
  const bytes=s=>Uint8Array.from(atob(s),v=>v.charCodeAt(0));
  globalThis.fixtures={vp8:bytes('${vp8}'),vp9:bytes('${vp9}'),h264:bytes('${h264}'),h265:bytes('${h265}'),av1:bytes('${av1}')};
  const go=new Go();WebAssembly.instantiate(bytes('${bin}'),go.importObject).then(r=>go.run(r.instance)).catch(e=>{globalThis.result='FAIL: '+e;document.querySelector('#status').textContent=globalThis.result});
  </script>`;
  const pageFile=join(dir,'index.html'); await writeFile(pageFile,html);
  browser=await chromium.launch({headless:true,executablePath:process.env.CHROMIUM_BIN||undefined,args:['--no-sandbox','--disable-dev-shm-usage']});
  const page=await browser.newPage({viewport:{width:900,height:1400}});
  page.on('console',m=>console.log(m.text()));
  page.on('pageerror',m=>console.error(m));
  await page.goto(pathToFileURL(pageFile).href);
  await page.waitForFunction(()=>typeof globalThis.result==='string',{},{timeout:40000});
  const result=await page.locator('#status').textContent();console.log(result);
  if(process.env.SCREENSHOT)await page.screenshot({path:resolve(process.env.SCREENSHOT)});
  if(result!=='PASS')process.exitCode=1;
}finally{if(browser)await browser.close();await rm(dir,{recursive:true,force:true});}
