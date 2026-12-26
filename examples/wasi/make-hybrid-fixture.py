#!/usr/bin/env python3
"""Test only: generate an actual 2-picture baseline H264 fixture via FFmpeg."""
import subprocess,sys,pathlib
out=pathlib.Path(sys.argv[1])
colors=[bytes((20,70,120,255)),bytes((110,35,175,255))]
raw=b"".join(c*(320*180) for c in colors)
subprocess.run(["ffmpeg","-hide_banner","-loglevel","error","-y","-f","rawvideo","-pix_fmt","bgra","-s","320x180","-r","15","-i","pipe:0","-frames:v","2","-c:v","libx264","-threads","1","-pix_fmt","yuv420p","-profile:v","baseline","-preset","ultrafast","-tune","zerolatency","-x264-params","scenecut=0:keyint=60:min-keyint=60:bframes=0","-f","h264",str(out)],input=raw,check=True)
decoded=subprocess.run(["ffmpeg","-hide_banner","-loglevel","error","-f","h264","-i",str(out),"-f","rawvideo","-pix_fmt","bgra","pipe:1"],check=True,capture_output=True).stdout
assert len(decoded)==len(raw)
for i,c in enumerate(colors):
    center=i*320*180*4+(90*320+160)*4
    pixel=decoded[center:center+4]
    assert all(abs(x-y)<=8 for x,y in zip(pixel,c)),(pixel,c)
    print("actual FFmpeg-decoded frame",i+1,list(pixel),"expected",list(c))
print("PASS real H264 baseline key+delta color fixture",out.stat().st_size,"bytes; not native hardware")
