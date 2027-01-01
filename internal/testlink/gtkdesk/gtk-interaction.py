#!/usr/bin/python3
"""Test-owned GTK document and moving preview; no access to user files."""
import sys
import gi
gi.require_version("Gtk", "3.0")
from gi.repository import Gtk, Gdk, GdkPixbuf, GLib

photo = GdkPixbuf.Pixbuf.new_from_file_at_scale(sys.argv[1], 700, 520, False)
win = Gtk.Window(title="go-desktop owned GTK interaction")
win.set_decorated(False)
win.set_default_size(800, 600)
win.set_resizable(False)
win.move(0, 0)
root = Gtk.Fixed()
win.add(root)
count = 0
motion = 0
dragging = False
drag_x = 150
drag_y = 180

marker = Gtk.Image()
root.put(marker, 0, 0)
label = Gtk.Label(label="SDK desktop • Editor + moving preview")
root.put(label, 56, 6)
def marker_draw():
    pix = GdkPixbuf.Pixbuf.new(GdkPixbuf.Colorspace.RGB, False, 8, 40, 30)
    pix.fill((((count*37+40)%256)<<24) | (((count*73+50)%256)<<16) | (((count*109+60)%256)<<8) | 255)
    marker.set_from_pixbuf(pix)
def mark(kind):
    global count
    count += 1
    label.set_text("SDK desktop • %d: %s" % (count, kind))
    marker_draw()
    return False
marker_draw()

text = Gtk.TextView()
text.set_wrap_mode(Gtk.WrapMode.WORD)
text.set_monospace(True)
text.set_left_margin(14)
buf = text.get_buffer()
buf.set_text("\n".join("%03d  go-desktop / Desktop capture and input integration" % n for n in range(1, 100)))
buf.place_cursor(buf.get_start_iter())
scroll = Gtk.ScrolledWindow()
scroll.set_size_request(340, 550)
scroll.add(text)
root.put(scroll, 8, 42)
buf.connect("changed", lambda *_: mark("typing"))
text.connect("scroll-event", lambda *_: mark("document scroll"))

# Actual image widget changes independently of the document; GTK's native
# EventBox receives drag gestures. Avoid optional Python Cairo bindings.
preview = Gtk.EventBox()
preview.set_size_request(440, 550)
preview.add_events(Gdk.EventMask.BUTTON_PRESS_MASK | Gdk.EventMask.BUTTON_RELEASE_MASK | Gdk.EventMask.POINTER_MOTION_MASK)
pane = Gtk.Fixed()
preview.add(pane)
picture = Gtk.Image()
pane.put(picture, 0, 16)
panel = Gtk.EventBox()
panel.set_size_request(90, 52)
panel.add(Gtk.Label(label="DRAG"))
css=Gtk.CssProvider()
css.load_from_data(b"eventbox#dragpanel {background-color:#152b42;color:#ffda47;border:2px solid #ffda47;}")
panel.set_name("dragpanel")
panel.get_style_context().add_provider(css, Gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
pane.put(panel, drag_x-45, drag_y-26)
root.put(preview, 352, 42)
def paint():
    picture.set_from_pixbuf(photo.new_subpixbuf(motion%260, 30, 440, 430))
paint()
def press(_, ev):
    global dragging
    if ev.button == 1:
        dragging = True
    return True
def move(_, ev):
    global drag_x, drag_y
    if dragging:
        drag_x, drag_y = int(ev.x), int(ev.y)
        pane.move(panel, drag_x-45, drag_y-26)
    return True
def release(_, ev):
    global dragging
    if ev.button == 1 and dragging:
        dragging = False
        mark("window drag")
    return True
preview.connect("button-press-event", press)
preview.connect("motion-notify-event", move)
preview.connect("button-release-event", release)
def tick():
    global motion
    if count >= 9:
        return False
    motion += 3
    paint()
    return True
GLib.timeout_add(65, tick)
win.connect("destroy", Gtk.main_quit)
win.show_all()
text.grab_focus()
Gtk.main()
