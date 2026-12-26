//go:build arm64 && !purego

#include "textflag.h"

DATA ·codecRGBShuffle+0(SB)/8, $0x090a040506000102
DATA ·codecRGBShuffle+8(SB)/8, $0x808080800c0d0e08
GLOBL ·codecRGBShuffle(SB), RODATA|NOPTR, $16

// LD4 deinterleaves sixteen BGRA pixels. ST3 writes exactly 48 bytes,
// interleaving the three color channels and dropping alpha. The vector
// register ordering in the RGB branch is explicit, not architecture endian
// dependent. All ARM64 Go targets are little-endian.
TEXT ·pack24NEON(SB), NOSPLIT, $0-56
	MOVD	dst_base+0(FP), R0
	MOVD	src_base+24(FP), R1
	MOVD	src_len+32(FP), R2
	MOVD	rgb+48(FP), R3
	CBNZ	R3, rgbLoop
bgrLoop:
	CMP	$64, R2
	BLT	packDone
	VLD4.P	64(R1), [V0.B16, V1.B16, V2.B16, V3.B16]
	VST3.P	[V0.B16, V1.B16, V2.B16], 48(R0)
	SUB	$64, R2
	B	bgrLoop
rgbLoop:
	CMP	$64, R2
	BLT	packDone
	VLD4.P	64(R1), [V0.B16, V1.B16, V2.B16, V3.B16]
	VORR	V0.B16, V0.B16, V4.B16
	VORR	V2.B16, V2.B16, V0.B16
	VORR	V4.B16, V4.B16, V2.B16
	VST3.P	[V0.B16, V1.B16, V2.B16], 48(R0)
	SUB	$64, R2
	B	rgbLoop
packDone:
	RET

// Four-pixel predictor groups: preserve signed 16-bit intermediate
// left+up-upperLeft, saturate to unsigned 8-bit, subtract modulo 256,
// then drop alpha and reverse B/R via TBL. The caller handles pixel 0
// and the remainder; row pointers here include the boundary pixel.
TEXT ·gradientRowNEON(SB), NOSPLIT, $0-72
	MOVD	dst_base+0(FP), R0
	MOVD	dst_len+8(FP), R1
	MOVD	row_base+24(FP), R2
	MOVD	prev_base+48(FP), R3
	MOVD	$·codecRGBShuffle(SB), R4
	VLD1	(R4), [V16.B16]
	ADD	$4, R2
	ADD	$4, R3
gradientLoop:
	CMP	$12, R1
	BLT	gradientDone
	SUB	$4, R2, R4
	SUB	$4, R3, R5
	VLD1	(R4), [V0.B16] // left
	VLD1	(R3), [V1.B16] // up
	VLD1	(R5), [V2.B16] // upper left
	VLD1	(R2), [V3.B16] // current
	VUXTL	V0.B8, V4.H8
	VUXTL2	V0.B16, V5.H8
	VUXTL	V1.B8, V6.H8
	VUXTL2	V1.B16, V7.H8
	VUXTL	V2.B8, V8.H8
	VUXTL2	V2.B16, V9.H8
	VADD	V6.H8, V4.H8, V4.H8
	VADD	V7.H8, V5.H8, V5.H8
	VSUB	V8.H8, V4.H8, V4.H8
	VSUB	V9.H8, V5.H8, V5.H8
	VSQXTUN	V4.H8, V0.B8
	VSQXTUN2 V5.H8, V0.B16
	VSUB	V0.B16, V3.B16, V3.B16
	VTBL	V16.B16, [V3.B16], V3.B16
	VMOV	V3.D[0], R4
	VMOV	V3.S[2], R5
	MOVD	R4, (R0)
	MOVW	R5, 8(R0)
	ADD	$16, R2
	ADD	$16, R3
	ADD	$12, R0
	SUB	$12, R1
	B	gradientLoop
gradientDone:
	RET
