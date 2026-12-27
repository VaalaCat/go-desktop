// Deterministic real Chromium/Go-WASM/Canvas acceptance. The transport is an
// owned, in-page bounded byte pump, not a physical desktop or WAN benchmark.
// Usage: node incremental-live.mjs dist/web
import {createRequire} from 'node:module';
import {createServer} from 'node:http';
import {readFile} from 'node:fs/promises';
import {resolve, join} from 'node:path';
import assert from 'node:assert/strict';
const {chromium}=createRequire(import.meta.url)(process.env.PLAYWRIGHT_PACKAGE||'playwright');
const web=resolve(process.argv[2]||'dist/web');
const allowed = {'/desktop-viewer.js':'text/javascript','/input.js':'text/javascript','/wasm_exec.js':'text/javascript','/go-desktop-browser.wasm':'application/wasm'};
const http=createServer(async(req,res)=>{
  if(req.url==='/') {res.setHeader('content-type','text/html');res.end('<!doctype html><title>go-desktop incremental acceptance</title><body style="margin:0;background:#222;display:grid;place-content:center;min-height:100vh"><canvas id="screen" style="max-width:95vw;max-height:95vh;object-fit:contain"></canvas>');return;}
  if(req.url==='/incremental-viewer-fixture.mjs'){res.setHeader('content-type','text/javascript');res.end(await readFile(new URL('./incremental-viewer-fixture.mjs',import.meta.url)));return;}
  if(!Object.hasOwn(allowed,req.url)){res.writeHead(404).end();return;}
  try {res.setHeader('content-type',allowed[req.url]);res.end(await readFile(join(web,req.url)));}catch{res.writeHead(404).end();}
});
await new Promise(r=>http.listen(0,'127.0.0.1',r));
let browser;
try {
  browser=await chromium.launch({executablePath:process.env.CHROMIUM_BIN||undefined,headless:true,args:['--no-sandbox','--disable-dev-shm-usage']});
  const page=await browser.newPage({viewport:{width:1340,height:940}});
  await page.goto(`http://127.0.0.1:${http.address().port}/`);
  const results=[];
  for(const protocol of ['rfb','native']) for(const incremental of [false,true]) {
    const result=await page.evaluate(async(args)=>{
      const {runIncrementalFixture}=await import('/incremental-viewer-fixture.mjs');
      return runIncrementalFixture(args);
    },{protocol,incremental});
    results.push(result);console.log(JSON.stringify(result));
    if(process.env.SCREENSHOT&&incremental)await page.locator('#screen').screenshot({path:resolve(process.env.SCREENSHOT+'-'+protocol+'.png')});
  }
  for(const protocol of ['rfb','native']){const [full,delta]=results.filter(x=>x.protocol===protocol);assert(delta.pixelBytes<full.pixelBytes);}
  console.log('PASS actual Chromium/Go WASM/Canvas: full and incremental RFB + Native Session; 48 deterministic updates RGB exact, static suppression, resize full repaint.');
} finally {await browser?.close();await new Promise(r=>http.close(r));}
