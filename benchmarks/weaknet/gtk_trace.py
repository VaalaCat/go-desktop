#!/usr/bin/env python3
"""Capture actual GTK-rendered editor, list scrolling and window motion.
Use only the isolated authenticated Xorg fixture started by gtk_trace.sh.
Never points at a user's interactive X display.
"""
import argparse
import hashlib
import os
import time
from pathlib import Path
import gi
gi.require_version("Gtk","3.0")
from gi.repository import Gtk, Gdk, Pango

def flush():
    end=time.monotonic()+0.035
    while time.monotonic()<end:
        while Gtk.events_pending(): Gtk.main_iteration_do(False)
        time.sleep(.001)
    Gdk.Display.get_default().sync()

def capture(scene,path,width,height):
    if os.environ.get("GO_DESKTOP_TEST_X11_OWNED")!="1":
        raise RuntimeError("requires a test-owned Xorg fixture")
    root=Gdk.get_default_root_window()
    if root.get_width()!=width or root.get_height()!=height:
        raise RuntimeError("unexpected isolated screen geometry")
    window=Gtk.Window()
    window.set_decorated(False);window.set_default_size(width,height)
    window.move(0,0)
    layout=Gtk.Box(orientation=Gtk.Orientation.VERTICAL,spacing=8)
    window.add(layout)
    toolbar=Gtk.HeaderBar();toolbar.set_title("Workspace · Local engineering project")
    layout.pack_start(toolbar,False,False,0)
    body=Gtk.Paned(orientation=Gtk.Orientation.HORIZONTAL)
    layout.pack_start(body,True,True,0)
    nav=Gtk.ListBox()
    for name in ["Overview","Documents","Terminal","Files","Activity","Preferences"]:
        row=Gtk.Label(label=name,xalign=0);row.set_margin_start(10);row.set_margin_top(10);row.set_margin_bottom(10);nav.add(row)
    body.pack1(nav,False,False)
    nav.set_size_request(150,-1)
    editor=Gtk.TextView()
    editor.set_wrap_mode(Gtk.WrapMode.WORD_CHAR)
    editor.set_left_margin(12);editor.set_right_margin(12);editor.set_top_margin(12)
    if scene=="editor":
        editor.set_monospace(True)
        text="package desktop\n\n"+ "\n".join(f"func handle{i}(ctx context.Context) error {{\n    return ctx.Err()\n}}" for i in range(80))
    else:
        text="Weekly engineering report\n\n"+"\n\n".join(f"Review item {i:03d}\nRecord the implementation decisions, measured performance, and next steps.\nCheck the desktop on common workflows and compare resource consumption." for i in range(150))
    buf=editor.get_buffer();buf.set_text(text)
    scroll=Gtk.ScrolledWindow();scroll.add(editor)
    body.pack2(scroll,True,False)
    footer=Gtk.Label(label="Local fixture · No network · No private screen",xalign=0)
    layout.pack_end(footer,False,False,0)
    window.show_all()
    popup=None
    if scene=="drag":
        popup=Gtk.Window();popup.set_decorated(False);popup.set_default_size(320,250)
        box=Gtk.Box(orientation=Gtk.Orientation.VERTICAL,spacing=8);popup.add(box)
        title=Gtk.HeaderBar();title.set_title("Project files");box.pack_start(title,False,False,0)
        for name in ("README.md","session.go","performance.json","report.html","go.mod"):
            label=Gtk.Label(label=name,xalign=0);label.set_margin_start(14);box.pack_start(label,False,False,0)
        popup.show_all();popup.move(190,90)
    flush()
    with path.open("wb") as out:
        for i in range(120):
            if scene=="scroll":
                scroll.get_vadjustment().set_value(i*15)
            elif scene=="editor" and i%3==0:
                end=buf.get_end_iter()
                buf.insert(end,f"\n// Frame {i}: verify latency and ownership")
                editor.scroll_to_iter(buf.get_end_iter(),0,False,0,0)
                footer.set_text(f"Local build: PASS {i} checks")
            elif scene=="drag":
                popup.move(170+int((width-510)*(1-abs((i%80)/40-1))),70+(i%45))
            flush()
            pix=Gdk.pixbuf_get_from_window(root,0,0,width,height)
            if pix is None or pix.get_n_channels()!=3:
                raise RuntimeError("failed to capture isolated RGB24 root")
            data=pix.get_pixels();stride=pix.get_rowstride()
            for y in range(height):
                out.write(data[y*stride:y*stride+width*3])
    if popup: popup.destroy()
    window.destroy()
    with path.open("rb") as f:
        print(scene,hashlib.file_digest(f,"sha256").hexdigest())

if __name__=="__main__":
    p=argparse.ArgumentParser()
    p.add_argument("scene",choices=["scroll","editor","drag"])
    p.add_argument("output",type=Path)
    p.add_argument("--width",type=int,default=800)
    p.add_argument("--height",type=int,default=600)
    args=p.parse_args()
    capture(args.scene,args.output,args.width,args.height)
