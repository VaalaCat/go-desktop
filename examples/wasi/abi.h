#ifndef GO_DESKTOP_WASI_ABI_H
#define GO_DESKTOP_WASI_ABI_H
#include <stdint.h>
/* WASM instance exports, NOT native C function pointers. All offsets/lengths
 * are wasm32 linear-memory addresses from gd_alloc. Host calls are serial. */
uint32_t gd_abi_version(void); /* 1 */
uint32_t gd_alloc(uint32_t bytes); /* 0 = allocation rejected */
void gd_free(uint32_t offset);
uint32_t gd_client_create(uint32_t queue_capacity, uint32_t max_pixels, uint32_t allow_trusted_none);
uint32_t gd_server_create(uint32_t queue_capacity, uint32_t max_pixels, uint32_t width, uint32_t height, uint32_t allow_trusted_none);
/* Optional metadata flag bits: independent cursor 1, clipboard 2,
 * continuous updates 4. */
#define GD_META_CURSOR 1
#define GD_META_CLIPBOARD 2
#define GD_META_CONTINUOUS_UPDATES 4
/* Server permission and client quality offer are independent; level 0 stays exact, 1..10 map to 10..100. */
#define GD_META_ALLOW_JPEG 8
#define GD_META_JPEG_QUALITY_LEVEL(level) ((uint32_t)(level) << 4)
uint32_t gd_client_create_with_options(uint32_t queue_capacity,uint32_t max_pixels,uint32_t allow_trusted_none,uint32_t flags);
uint32_t gd_server_create_with_options(uint32_t queue_capacity,uint32_t max_pixels,uint32_t width,uint32_t height,uint32_t allow_trusted_none,uint32_t flags);
/* Direct go-desktop Session peers (not RFB). trusted_stream must be 1;
 * caller provides authentication and access control outside the module. */
#define GD_NATIVE_CURSOR 1
#define GD_NATIVE_CLIPBOARD 2
#define GD_NATIVE_INPUT 4
/* Video-only native Session client; host owns H.264 decoding/rendering. */
uint32_t gd_native_video_client_create(uint32_t queue_capacity,uint32_t max_pixels,uint32_t trusted_stream,uint32_t flags);
/* One complete Annex-B packet; 1=consumed, 0=pending, -2=short buffer (required bytes in metadata), -1=unavailable.
 * Metadata: little-endian sequence:u64, width:u32, height:u32, reset:u32, bytes:u32 (24 B).
 * Query via ptr=0/capacity=0 without consumption. No GPU pointer crosses ABI. */
int32_t gd_native_video_copy(uint32_t handle,uint32_t ptr,uint32_t capacity,uint32_t meta_ptr);
uint32_t gd_native_client_create(uint32_t queue_capacity,uint32_t max_pixels,uint32_t trusted_stream,uint32_t flags);
uint32_t gd_native_server_create(uint32_t queue_capacity,uint32_t max_pixels,uint32_t width,uint32_t height,uint32_t trusted_stream,uint32_t flags);
/* Native optional independent reliable picture and best-effort preview queues.
 * Zero extra capacity retains the original single stream. Host authenticates
 * and pairs every lane. Mode 0 exact, 1 video, 2 hybrid, 3 region;
 * options: JPEG 8, displays 16, resize 32 in the lane API only.
 * Picture capacity <=16MiB; Preview capacity 256..262144 bytes.
 */
#define GD_NATIVE_LANE_CONTROL 0
#define GD_NATIVE_LANE_PICTURE 1
#define GD_NATIVE_LANE_PREVIEW 2
uint32_t gd_native_lane_client_create(uint32_t control_capacity,uint32_t max_pixels,uint32_t trusted,uint32_t flags,uint32_t mode,uint32_t codecs,uint32_t extensions,uint32_t picture_capacity,uint32_t preview_capacity,uint32_t picture_window,uint32_t picture_bytes);
uint32_t gd_native_lane_server_create(uint32_t control_capacity,uint32_t max_pixels,uint32_t width,uint32_t height,uint32_t trusted,uint32_t flags,uint32_t picture_capacity,uint32_t preview_capacity);
int32_t gd_native_lane_feed(uint32_t handle,uint32_t lane,uint32_t ptr,uint32_t len);
int32_t gd_native_lane_drain(uint32_t handle,uint32_t lane,uint32_t ptr,uint32_t capacity);
/* 16 bytes LE: inputFree, outputReady, inputEnded, closed (u32 each).
 * For Preview, outputReady is the next datagram size. A declined packet
 * (return 0) is dropped, not retried. Drain -2 = destination too short. */
int32_t gd_native_lane_info(uint32_t handle,uint32_t lane,uint32_t meta_ptr);
int32_t gd_native_lane_end(uint32_t handle,uint32_t lane);
/* Optional mixed JPEG/PNG update. 24-byte LE metadata:
 * sequence:u64, width:u32, height:u32, tile count:u32, required bytes:u32.
 * Record payload: x,y,w,h,codec,length (u32 LE each), then encoded bytes.
 * 1 consumed; 0 no pending raster; -2 short buffer (metadata filled);
 * -1 unavailable. Query with ptr=0/capacity=0, non-consuming. */
/* Metadata: 24 bytes like raster_copy, followed by u32 reset. Record codec zero clears. */
int32_t gd_native_preview_copy(uint32_t session,uint32_t destination,uint32_t capacity,uint32_t metadata);
int32_t gd_native_raster_copy(uint32_t handle,uint32_t ptr,uint32_t capacity,uint32_t meta_ptr);
int32_t gd_send_physical_key(uint32_t handle,uint32_t hid_usage,uint32_t down);
int32_t gd_type_text(uint32_t handle,uint32_t ptr,uint32_t len);
/* Direct Session clipboard: independently allocated UTF-8 and PNG buffers,
 * combined content <= 8MiB; ptr=0,len=0 for absent format. Copy meta is
 * 16 bytes LE: sequence:u64, text length:u32, PNG length:u32. Query with
 * zero capacities to obtain necessary sizes (-2 for a nonempty clipboard). */
int32_t gd_native_set_clipboard(uint32_t handle,uint32_t text_ptr,uint32_t text_len,uint32_t png_ptr,uint32_t png_len);
int32_t gd_native_publish_clipboard(uint32_t handle,uint32_t text_ptr,uint32_t text_len,uint32_t png_ptr,uint32_t png_len);
int32_t gd_native_clipboard_copy(uint32_t handle,uint32_t text_ptr,uint32_t text_capacity,uint32_t png_ptr,uint32_t png_capacity,uint32_t meta_ptr);
/* PNG of the most recently consumed gd_next_input event. Copy before
 * calling gd_next_input again. Negative returns indicate error. */
int32_t gd_native_input_png_size(uint32_t handle);
int32_t gd_native_input_png_copy(uint32_t handle,uint32_t ptr,uint32_t capacity);
#define GD_NATIVE_CLIPBOARD_PNG_LENGTH 12
#define GD_INPUT_KIND_KEYSYM 1
#define GD_INPUT_KIND_POINTER 2
#define GD_INPUT_KIND_CLIPBOARD 3
#define GD_INPUT_KIND_PHYSICAL_KEY 4 /* HID usage in GD_INPUT_KEYSYM */
#define GD_INPUT_KIND_TEXT 5 /* UTF-8 via gd_input_text_copy */
#define GD_INPUT_KIND_SCROLL 8
#define GD_SCROLL_PIXELS 1
#define GD_SCROLL_WHEEL120 2
#define GD_NATIVE_SCROLL_PIXELS_FLAG 64
#define GD_NATIVE_SCROLL_WHEEL120_FLAG 128
uint32_t gd_native_scroll_units(uint32_t handle);
int32_t gd_native_send_scroll(uint32_t handle,uint32_t x,uint32_t y,uint32_t unit,int32_t dx,int32_t dy,uint32_t frame_width,uint32_t frame_height,uint32_t end);
/* Call after gd_next_input returns kind 8: 24-byte LE unit,dx,dy,end(u8+pad),width,height. */
int32_t gd_native_last_scroll(uint32_t handle,uint32_t ptr);
int32_t gd_cursor_info(uint32_t handle,uint32_t info_ptr); /* 40 bytes: 1 ready, 0 absent */
int32_t gd_cursor_copy_snapshot(uint32_t handle,uint32_t ptr,uint32_t len,uint32_t info_ptr);
int32_t gd_publish_cursor(uint32_t handle,uint32_t ptr,uint32_t len,uint32_t width,uint32_t height,uint32_t x,uint32_t y,uint32_t hotspot_x,uint32_t hotspot_y,uint32_t visible);
int32_t gd_clipboard_copy_snapshot(uint32_t handle,uint32_t ptr,uint32_t len,uint32_t info_ptr); /* 16-byte metadata */
int32_t gd_publish_clipboard(uint32_t handle,uint32_t ptr,uint32_t len);
#define GD_CURSOR_WIDTH 0
#define GD_CURSOR_HEIGHT 4
#define GD_CURSOR_STRIDE 8 /* RGBA8 */
#define GD_CURSOR_X 12
#define GD_CURSOR_Y 16
#define GD_CURSOR_HOTSPOT_X 20
#define GD_CURSOR_HOTSPOT_Y 24
#define GD_CURSOR_VISIBLE 28 /* u8 */
#define GD_CURSOR_SHAPE_ID 32 /* u64 */
#define GD_CLIPBOARD_SEQUENCE 0 /* u64 */
#define GD_CLIPBOARD_LENGTH 8 /* u32 UTF-8 bytes */
void gd_close(uint32_t handle);
void gd_step(void);
int32_t gd_feed(uint32_t handle,uint32_t ptr,uint32_t len);
int32_t gd_drain(uint32_t handle,uint32_t ptr,uint32_t len);
int32_t gd_end_input(uint32_t handle);
int32_t gd_status(uint32_t handle); /* 1 connecting, 2 ready, 3 closed, 4 failed */
int32_t gd_queue_info(uint32_t handle,uint32_t ptr); /* 16 bytes */
int32_t gd_last_error(uint32_t handle,uint32_t ptr,uint32_t len);
int32_t gd_frame_info(uint32_t handle,uint32_t ptr); /* 24 bytes */
int32_t gd_frame_copy(uint32_t handle,uint32_t ptr,uint32_t len);
/* Atomic metadata + pixel snapshot. Separate info allocation; -2 if short. */
int32_t gd_frame_copy_snapshot(uint32_t handle,uint32_t ptr,uint32_t len,uint32_t info_ptr);
int32_t gd_publish_frame(uint32_t handle,uint32_t ptr,uint32_t len,uint32_t width,uint32_t height);
int32_t gd_send_key(uint32_t handle,uint32_t keysym,uint32_t down);
int32_t gd_send_pointer(uint32_t handle,uint32_t x,uint32_t y,uint32_t buttons);
int32_t gd_send_clipboard(uint32_t handle,uint32_t ptr,uint32_t len);
int32_t gd_next_input(uint32_t handle,uint32_t ptr); /* 24 bytes, 0 no event, 1 event */
int32_t gd_input_text_copy(uint32_t handle,uint32_t ptr,uint32_t len);
/* All metadata is explicitly little endian, no struct ABI packing assumed. */
#define GD_FRAME_WIDTH 0
#define GD_FRAME_HEIGHT 4
#define GD_FRAME_STRIDE 8 /* BGRA8, tightly packed width*4 */
#define GD_FRAME_SEQUENCE 16 /* u64 */
#define GD_QUEUE_STATUS 0
#define GD_QUEUE_INPUT_FREE 4
#define GD_QUEUE_OUTPUT_READY 8
#define GD_QUEUE_INPUT_ENDED 12 /* u8 */
#define GD_QUEUE_CLOSED 13 /* u8 */
#define GD_INPUT_KIND 0
#define GD_INPUT_KEYSYM 4
#define GD_INPUT_DOWN 8 /* u8 */
#define GD_INPUT_BUTTONS 9 /* u8 */
#define GD_INPUT_X 12
#define GD_INPUT_Y 16
#define GD_INPUT_TEXT_LENGTH 20

/* Native hybrid client: optional extension, accepts legacy exact peer. */
uint32_t gd_native_hybrid_client_create(uint32_t capacity,uint32_t max_pixels,uint32_t trusted,uint32_t flags);
/* 32-byte LE meta: u64 sequence; u32 mode(1=BGRA,2=H264),width,height,stride,reset,bytes. */
int32_t gd_native_visual_copy(uint32_t id,uint32_t dst,uint32_t capacity,uint32_t meta);


/* Region client: v2 metadata 56B (P14 32B + ROI x,y,w,h and BGRA/Annex-B byte counts).
 * Copy returns same codes as gd_native_visual_copy. Payload BGRA then Annex-B. */
uint32_t gd_native_region_client_create(uint32_t capacity,uint32_t max_pixels,uint32_t trusted,uint32_t features);
int32_t gd_native_visual_copy_v2(uint32_t id,uint32_t dst,uint32_t capacity,uint32_t meta);

/* Explicit multi-codec offer bitmask, independent of flags. Server chooses
 * its preferred mutual codec. Zero/unknown bits are rejected.
 * Old copy functions reject these new handles without consuming a packet. */
#define GD_CODEC_H264 1
#define GD_CODEC_H265 2
#define GD_CODEC_AV1  3
#define GD_CODEC_VP8  4
#define GD_CODEC_VP9  5
#define GD_CODEC_MASK(codec_id) (1u << ((codec_id)-1u))
uint32_t gd_native_video_client_create_with_codecs(uint32_t capacity,uint32_t max_pixels,uint32_t trusted,uint32_t flags,uint32_t codec_mask);
uint32_t gd_native_hybrid_client_create_with_codecs(uint32_t capacity,uint32_t max_pixels,uint32_t trusted,uint32_t flags,uint32_t codec_mask);
uint32_t gd_native_region_client_create_with_codecs(uint32_t capacity,uint32_t max_pixels,uint32_t trusted,uint32_t flags,uint32_t codec_mask);
/* New video meta: legacy 24 B + 32 B codec metadata; total 56 B.
 * Payload: config bytes followed by encoded access unit, <=16MiB total.
 * New visual meta: legacy v2 56 B + 32 B codec metadata; total 88 B.
 * Payload: BGRA (if any), config, encoded access unit. VideoBytes equals
 * ConfigBytes + DataBytes. Legacy H264 uses time_scale=0, no config.
 * Lossless-only codec metadata is zero. All fields little-endian.
 * v2/v3 also accept old handles; same result codes as earlier copies. */
#define GD_VIDEO_V2_META_BYTES 56
#define GD_VISUAL_V3_META_BYTES 88
#define GD_VIDEO_CODEC_META_OFFSET 24
#define GD_VISUAL_CODEC_META_OFFSET 56
#define GD_CODEC_META_ID 0
#define GD_CODEC_META_CONFIG_BYTES 4
#define GD_CODEC_META_DATA_BYTES 8
#define GD_CODEC_META_TIME_SCALE 12
#define GD_CODEC_META_PTS 16 /* signed 64-bit */
#define GD_CODEC_META_KEYFRAME 24
#define GD_CODEC_META_RESERVED 28
int32_t gd_native_video_copy_v2(uint32_t id,uint32_t dst,uint32_t capacity,uint32_t meta);
int32_t gd_native_visual_copy_v3(uint32_t id,uint32_t dst,uint32_t capacity,uint32_t meta);
/* Token of last consumed reliable visual, or zero for preview/unavailable.
 * Report stage 2 after draw submission, 3 after actual presentation. */
uint32_t gd_native_visual_delivery_id(uint32_t id);
int32_t gd_native_report_presentation(uint32_t id,uint32_t delivery_id,uint32_t stage);

/* P25 optional extensions (no new mandatory ABI). Explicitly opt in to
 * remote file clipboard, semantic tree/actions or virtual output controls.
 * mode: exact=0, video=1, hybrid=2, region=3. codec mask 0 preserves legacy.
 * JSON request length <=64KiB; file-write data <=64KiB, separate from JSON.
 * Generation and offsets are decimal JSON strings. Single pending result.
 * Copy returns 0 pending, -2 short (writes required lengths; no consume),
 * 1 success or -1 invalid. info8 = two little-endian uint32 lengths.
 * Result JSON <=128KiB; result chunk <=64KiB. */
#define GD_EXT_FILES 1u
#define GD_EXT_SEMANTIC 2u
#define GD_EXT_SEMANTIC_ACTIONS 4u
#define GD_EXT_VIRTUAL_OUTPUTS 8u
#define GD_EXT_VIRTUAL_OUTPUT_MANAGEMENT 16u
uint32_t gd_native_extended_client_create(uint32_t capacity,uint32_t max_pixels,uint32_t trusted,uint32_t flags,uint32_t mode,uint32_t codecs,uint32_t extensions);
uint32_t gd_native_extension_features(uint32_t id);
int32_t gd_native_extension_begin(uint32_t id,uint32_t json_ptr,uint32_t json_len,uint32_t data_ptr,uint32_t data_len);
int32_t gd_native_extension_copy(uint32_t id,uint32_t json_ptr,uint32_t json_capacity,uint32_t data_ptr,uint32_t data_capacity,uint32_t info8);

#endif
