# Raw sample range probe fixtures

These original, synthetic AVC Constrained Baseline fixtures encode a single
256×256 4:2:0 image. Each plane is divided into 4×4 equal cells. Cell
`4*y+x` in plane `p` (Y=0, Cb=1, Cr=2) is filled with code
`[0,16,64,128,192,235,240,255][(4*y+x+3*p)%8]`.
The two files represent the same actual sample bytes, with different
full/limited range metadata. They are used solely to detect inappropriate
range transformation in a local hardware codec.

Generated using FFmpeg/libx264 as a development tool, not a runtime dependency.
For `range-pc.h264`, set `pix=yuvj420p`, `range=pc`; for
`range-tv.h264`, set `pix=yuv420p`, `range=tv`.

```sh
ffmpeg -f rawvideo -pixel_format "$pix" -video_size 256x256 -framerate 30 \
  -color_range "$range" -colorspace bt709 -color_primaries bt709 -color_trc bt709 \
  -i range-probe.yuv -frames:v 1 -pix_fmt "$pix" \
  -c:v libx264 -profile:v baseline -preset ultrafast -tune zerolatency -qp 4 \
  -x264-params 'repeat-headers=1:keyint=1' \
  -color_range "$range" -colorspace bt709 -color_primaries bt709 -color_trc bt709 \
  -f h264 "range-$range.h264"
```

Decode each back to the matching pixel format; verified byte-for-byte against
the original raw planes using the independent FFmpeg decoder.
