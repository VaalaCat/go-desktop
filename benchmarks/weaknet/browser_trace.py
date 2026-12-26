#!/usr/bin/env python3
"""Render repeatable, offline everyday browser UI traces with Chromium.

Actual HTML layout, fonts and screenshots; no access to user windows,
accounts, network content or physical display. Optional benchmark dependency:
Python Playwright, Pillow, and an installed Chromium. Not an SDK dependency.
"""
import argparse
import io
import hashlib
from pathlib import Path
from PIL import Image
from playwright.sync_api import sync_playwright

HTML = """<!doctype html>
<html><head><meta charset="utf-8"><style>
*{box-sizing:border-box}body{margin:0;font:15px system-ui,sans-serif;background:#f4f6fa;color:#243044}
header{height:52px;background:white;display:flex;align-items:center;padding:0 24px;border-bottom:1px solid #dce2ec;gap:24px}
header b{color:#1763b6}header small{margin-left:auto;color:#64748b}
aside{position:absolute;top:52px;bottom:0;width:140px;background:#eef2f8;padding:18px 10px;border-right:1px solid #dce2ec}
aside div{padding:10px;border-radius:6px}aside div:first-child{background:#d6e8fc;color:#134d90}
main{position:absolute;left:140px;right:0;top:52px;bottom:0;overflow:auto;padding:18px 24px}
article{background:white;border:1px solid #dde3eb;border-radius:8px;margin-bottom:14px;padding:16px;box-shadow:0 1px 2px #d1d5db}
h1{font-size:22px;margin:0 0 8px}h2{font-size:18px;margin:0 0 6px}
p{line-height:1.5;margin:6px 0;color:#48576d}
.grid{display:grid;grid-template-columns:repeat(3,1fr);gap:8px}.tile{padding:9px;border-radius:5px;background:#e9eff7;font-size:12px}
.bar{height:6px;border-radius:3px;background:#3881cc;margin:6px 0}
#editor{height:185px;overflow:auto;border:1px solid #cfd7e2;padding:10px;font:13px/1.5 monospace;white-space:pre;background:#fafcff;outline:none}
#term{height:110px;overflow:hidden;background:#162332;color:#a5e6be;padding:9px;font:12px/1.4 monospace;white-space:pre}
#window{position:fixed;left:190px;top:88px;width:320px;max-width:55vw;background:#fff;box-shadow:0 12px 34px #26334444;border:1px solid #aab8cb;border-radius:8px;overflow:hidden;display:none}
#window h2{padding:10px;background:#d9e4f2}#window p{padding:0 12px 8px}
</style></head><body><header><b>Workspace</b><span>Documents</span><span>Projects</span><small>Local test workspace</small></header>
<aside><div>Overview</div><div>Documents</div><div>Activity</div><div>Files</div><div>Terminal</div></aside>
<main id="main"><article><h1>Weekly engineering report</h1><p>Overview of active projects, review progress, and the next milestones.</p>
<div class="grid"><div class="tile">Completed<div class="bar" style="width:82%"></div>82%</div><div class="tile">In review<div class="bar" style="width:55%"></div>55%</div><div class="tile">Open items<div class="bar" style="width:28%"></div>28%</div></div></article>
<section id="articles"></section></main>
<div id="window"><h2>Project files</h2><p>README.md</p><p>session.go</p><p>performance.json</p><p>report.html</p></div>
<script>
const articles=document.getElementById('articles');
const titles=['Planning notes','Review checklist','Resource usage','Interface changes','Runbook','Release summary','Team calendar','Documentation','Desktop support','Build matrix'];
for(let n=0;n<42;n++){
const el=document.createElement('article');
el.innerHTML='<h2>'+titles[n%titles.length]+' '+(n+1)+'</h2><p>Record the implementation decisions, measured performance, open questions and next steps.</p><p>Keep the working set small and verify the changes on representative platforms before release.</p><div class="grid"><div class="tile">CPU usage<div class="bar" style="width:'+((n*13)%95+5)+'%"></div></div><div class="tile">Memory<div class="bar" style="width:'+((n*17)%95+5)+'%"></div></div><div class="tile">Network<div class="bar" style="width:'+((n*23)%95+5)+'%"></div></div></div>';
articles.appendChild(el);
}
</script></body></html>"""

def render(path, scene, width, height, chromium):
    with sync_playwright() as pw:
        browser = pw.chromium.launch(executable_path=chromium, headless=True,
                                    args=["--no-sandbox","--disable-background-networking",
                                          "--disable-component-update","--disable-sync"])
        page = browser.new_page(viewport={"width":width,"height":height}, device_scale_factor=1)
        page.route("**/*", lambda route: route.abort())
        page.set_content(HTML)
        if scene == "editor":
            page.evaluate(r"""() => {
              const main=document.querySelector('#main');
              main.innerHTML='<article><h1>session.go</h1><div id="editor" contenteditable="true"></div></article><article><div id="term"></div></article>';
              document.querySelector('#editor').innerText=Array.from({length:28},(_,i)=>'func handle'+i+'(ctx context.Context) error {\n    return ctx.Err()\n}').join('\n');
              document.querySelector('#term').innerText='Build ready. Waiting for changes.';
            }""")
        if scene == "drag":
            page.evaluate("document.querySelector('#window').style.display='block'")
        with path.open("wb") as f:
            for i in range(120):
                if scene == "scroll":
                    page.evaluate("(n)=>document.querySelector('#main').scrollTop=n*16", i)
                elif scene == "editor":
                    if i%3==0:
                        page.evaluate(r"""(n)=>{
                          const editor=document.querySelector('#editor');
                          editor.innerText += '\n// check '+n+': frame ownership, input order and latency';
                          editor.scrollTop=editor.scrollHeight;
                          document.querySelector('#term').innerText=Array.from({length:5},(_,j)=>'PASS integration/session '+(n+j)+' 0.'+(n%90+10)+'s').join('\n');
                        }""",i)
                elif scene == "drag":
                    page.evaluate(r"""(n)=>{
                       const win=document.querySelector('#window');
                       const span=Math.max(30,innerWidth-win.offsetWidth-160);
                       win.style.left=(155+Math.round(span*(1-Math.abs((n%80)/40-1))))+'px';
                       win.style.top=(76+Math.round(45*Math.sin(n/15)))+'px';
                    }""",i)
                data=page.screenshot(animations="disabled", caret="hide")
                f.write(Image.open(io.BytesIO(data)).convert("RGB").tobytes())
        browser.close()
    with path.open("rb") as f:
        return hashlib.file_digest(f,"sha256").hexdigest()

def main():
    p=argparse.ArgumentParser()
    p.add_argument("name",choices=["scroll","editor","drag"])
    p.add_argument("output",type=Path)
    p.add_argument("--width",type=int,default=640)
    p.add_argument("--height",type=int,default=360)
    p.add_argument("--chromium",default=None,help="optional installed Chromium; otherwise use Playwright-managed headless shell")
    a=p.parse_args()
    print(a.name,render(a.output,a.name,a.width,a.height,a.chromium))

if __name__=="__main__":
    main()
