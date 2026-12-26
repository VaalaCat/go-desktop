import ctypes as c
import os
from pathlib import Path
g=c.CDLL('libgtk-3.so.0')
def f(name,type_,args):
 fn=getattr(g,name);fn.restype=type_;fn.argtypes=args;return fn
P=c.c_void_p; I=c.c_int; S=c.c_char_p
f('gtk_init',None,[P,P])(None,None)
win=f('gtk_window_new',P,[I])(0)
f('gtk_window_set_title',None,[P,S])(win,b'go-desktop AT-SPI fixture')
box=f('gtk_box_new',P,[I,I])(1,8)
f('gtk_container_add',None,[P,P])(win,box)
entry=f('gtk_entry_new',P,[])()
button=f('gtk_button_new_with_label',P,[S])(b'Apply fixture')
pack=f('gtk_box_pack_start',None,[P,P,I,I,c.c_uint])
pack(box,entry,0,0,0);pack(box,button,0,0,0)
out=Path(os.environ["GO_DESKTOP_AX_OUTPUT"])
def clicked(*_):
    out.write_text(f('gtk_entry_get_text',S,[P])(entry).decode())
callback=c.CFUNCTYPE(None,P,P)(clicked)
go=c.CDLL("libgobject-2.0.so.0")
go.g_signal_connect_data.argtypes=[P,S,P,P,P,I]
go.g_signal_connect_data(button,b"clicked",callback,None,None,0)
f('gtk_widget_show_all',None,[P])(win)
f('gtk_main',None,[])()
