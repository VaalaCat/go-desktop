Pinned optional VA-API engine subset from github.com/shibukawa/hwmediacodec
v0.6.0, Apache-2.0, original LICENSE retained. Imports relocated from
upstream internal packages only, no whole library fork and no new Go module.
The low-level VA bitstream/driver implementation already existed in the
SDK's pinned dependency. This small optional internal copy enables the
same initialized VADisplay and external native VASurfaceID, which the
public upstream CPU-buffer encoder does not yet expose. go-desktop delta:
borrowed display lifecycle and synchronous native encoder surface input;
no CPU upload in this entry point. Rebase/remove when upstream provides a
compatible native surface API. No GStreamer or FFmpeg runtime.
