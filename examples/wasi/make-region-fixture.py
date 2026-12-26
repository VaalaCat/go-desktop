#!/usr/bin/env python3
"""Real, test-only FFmpeg H264 ROI keyframe and delta plus independent decode."""
import subprocess,sys,pathlib
out=pathlib.Path(sys.argv[1])
w,h=320,192
rich=len(sys.argv)>2 and sys.argv[2]=="rich"
def pixel(x,y,s):
    if not rich:return (((x+s*19)^y)&255,(y*2+s*31)&255,(x//2+y//3+s*15)&255,255)
    xx=(x+s*8)%320
    z=((xx*0x9e3779b9)^(y*0x85ebca6b))&0xffffffff
    z^=z>>16;z=(z*0x7feb352d)&0xffffffff;z^=z>>15;z=(z*0x846ca68b)&0xffffffff;z^=z>>16
    v=z&127
    return v+xx%128,v+(y*2)%128,v+(xx//2+y//3)%128,255
raw=bytes(v for s in (2,3) for y in range(h) for x in range(w) for v in pixel(x,y,s))
subprocess.run(["ffmpeg","-hide_banner","-loglevel","error","-y","-f","rawvideo","-pix_fmt","bgra","-s","320x192","-r","15","-i","pipe:0","-frames:v","2","-c:v","libx264","-threads","1","-pix_fmt","yuv420p","-profile:v","baseline","-preset","ultrafast","-tune","zerolatency","-crf","18","-x264-params","scenecut=0:keyint=60:min-keyint=60:bframes=0","-f","h264",str(out)],input=raw,check=True)
dec=subprocess.run(["ffmpeg","-hide_banner","-loglevel","error","-f","h264","-i",str(out),"-f","rawvideo","-pix_fmt","bgra","pipe:1"],capture_output=True,check=True).stdout
assert len(dec)==len(raw)
mse=sum((a-b)**2 for i,(a,b) in enumerate(zip(raw,dec)) if i%4!=3)/(w*h*2*3)
print("Actual two decoded pictures",w,h,"encoded bytes",out.stat().st_size,"RGB MSE",round(mse,2))
assert mse<1500
