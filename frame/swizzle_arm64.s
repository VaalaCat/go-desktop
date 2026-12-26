//go:build arm64 && !purego

#include "textflag.h"

DATA ·swapRBMask+0(SB)/8, $0x0704050603000102
DATA ·swapRBMask+8(SB)/8, $0x0f0c0d0e0b08090a
GLOBL ·swapRBMask(SB), RODATA|NOPTR, $16
DATA ·swapAlphaMask+0(SB)/8, $0xff000000ff000000
DATA ·swapAlphaMask+8(SB)/8, $0xff000000ff000000
GLOBL ·swapAlphaMask(SB), RODATA|NOPTR, $16

TEXT ·swapRedBlueNEON(SB), NOSPLIT, $0-56
	MOVD dst_base+0(FP), R0
	MOVD src_base+24(FP), R1
	MOVD src_len+32(FP), R2
	MOVD alpha+48(FP), R3
	MOVD $·swapRBMask(SB), R4
	VLD1 (R4), [V16.B16]
	VEOR V17.B16, V17.B16, V17.B16
	CBZ R3, loop
	MOVD $·swapAlphaMask(SB), R4
	VLD1 (R4), [V17.B16]
loop:
	CMP $16, R2
	BLT done
	VLD1.P 16(R1), [V0.B16]
	VTBL V16.B16, [V0.B16], V0.B16
	VORR V17.B16, V0.B16, V0.B16
	VST1.P [V0.B16], 16(R0)
	SUB $16, R2
	B loop
done:
	RET
