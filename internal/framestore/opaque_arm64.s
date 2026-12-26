//go:build arm64 && !purego

#include "textflag.h"

// Normalize the four alpha lanes in each vector without testing the RGB
// bytes. Loop over full 64-byte groups; no read/write of padding.
TEXT ·opaqueNEON(SB), NOSPLIT, $0-24
	MOVD	row_base+0(FP), R0
	MOVD	row_len+8(FP), R1
	MOVD	$0xff000000, R2
	VDUP	R2, V0.S4
opaqueLoop:
	CMP	$64, R1
	BLT	opaqueDone
	VLD1	(R0), [V1.B16, V2.B16, V3.B16, V4.B16]
	VORR	V0.B16, V1.B16, V1.B16
	VORR	V0.B16, V2.B16, V2.B16
	VORR	V0.B16, V3.B16, V3.B16
	VORR	V0.B16, V4.B16, V4.B16
	VST1.P	[V1.B16, V2.B16, V3.B16, V4.B16], 64(R0)
	SUB	$64, R1
	B	opaqueLoop
opaqueDone:
	RET
