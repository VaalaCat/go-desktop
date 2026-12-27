// Actual Chromium DOM/PointerEvent dispatch against the deterministic mock
// digitizer sink. Not a physical touchscreen, pen, or OS injection benchmark.
import {createRequire} from "node:module";
import {createServer} from "node:http";
import {readFile} from "node:fs/promises";
const {chromium}=createRequire(import.meta.url)(process.env.PLAYWRIGHT_PACKAGE||"playwright");
const allowed=new Set(["/desktop-viewer.js","/input.js","/digitizer-viewer-fixture.mjs"]);
const http=createServer(async(req,res)=>{
  if(req.url==="/"){
    res.setHeader("content-type","text/html");
    res.end('<!doctype html><title>go-desktop digitizer lifecycle</title><canvas id="screen" style="display:block"></canvas>');
    return;
  }
  if(!allowed.has(req.url)){res.writeHead(404).end();return;}
  res.setHeader("content-type","text/javascript");
  try{res.end(await readFile(new URL("."+req.url,import.meta.url)));}catch{res.writeHead(404).end();}
});
await new Promise(r=>http.listen(0,"127.0.0.1",r));
let browser;
try {
  browser=await chromium.launch({executablePath:process.env.CHROMIUM_BIN||undefined,headless:true,args:["--no-sandbox","--disable-dev-shm-usage"]});
  const page=await browser.newPage();
  await page.goto("http://127.0.0.1:"+http.address().port+"/");
  const result=await page.evaluate(async()=>{
    const {runDigitizerViewerFixture}=await import("/digitizer-viewer-fixture.mjs");
    return runDigitizerViewerFixture(document.getElementById("screen"));
  });
  console.log(JSON.stringify(result));
  console.log("PASS actual Chromium DOM PointerEvents and Canvas: two touch contacts, pen metadata, ordered phases, cancel/blur/resize/stop, unsupported and explicit mouse mode (mock digitizer sink).");
}finally{await browser?.close();await new Promise(r=>http.close(r));}
