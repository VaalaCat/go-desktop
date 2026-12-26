//go:build amd64 && !purego

#include "textflag.h"

DATA ·codecRGBShuffle+0(SB)/8, $0x090a040506000102
DATA ·codecRGBShuffle+8(SB)/8, $0x808080800c0d0e08
GLOBL ·codecRGBShuffle(SB), RODATA|NOPTR, $16
DATA ·codecBGRShuffle+0(SB)/8, $0x0908060504020100
DATA ·codecBGRShuffle+8(SB)/8, $0x808080800e0d0c0a
GLOBL ·codecBGRShuffle(SB), RODATA|NOPTR, $16

// Four BGRA pixels -> exactly twelve RGB/BGR bytes. Unaligned input/output
// accepted. No read or write extends beyond the explicitly passed groups.
TEXT ·pack24SSSE3(SB), NOSPLIT, $0-56
	MOVQ dst_base+0(FP), DI
	MOVQ src_base+24(FP), AX
	MOVQ src_len+32(FP), CX
	MOVQ rgb+48(FP), R8
	TESTQ R8, R8
	JZ bgr
	MOVOU ·codecRGBShuffle(SB), X0
	JMP pack
bgr:
	MOVOU ·codecBGRShuffle(SB), X0
pack:
	CMPQ CX, $16
	JB packDone
	MOVOU 0(AX), X1
	PSHUFB X0, X1
	MOVQ X1, 0(DI)
	PSRLDQ $8, X1
	MOVQ X1, R8
	MOVL R8, 8(DI)
	ADDQ $16, AX
	ADDQ $12, DI
	SUBQ $16, CX
	JMP pack
packDone:
	RET

// Tight predictor per channel: clamp(left + up - upperLeft, 0, 255).
 // Widen to signed 16-bit before add/subtract, saturating pack back to bytes,
 // subtract modulo 256 (the wire residual), then shuffle BGRA to RGB.
 // row/prev include the first boundary pixel. Output starts at pixel 1.
TEXT ·gradientRowSSSE3(SB), NOSPLIT, $0-72
	MOVQ dst_base+0(FP), DI
	MOVQ dst_len+8(FP), CX
	MOVQ row_base+24(FP), AX
	MOVQ prev_base+48(FP), BX
	ADDQ $4, AX
	ADDQ $4, BX
	PXOR X0, X0
	MOVOU ·codecRGBShuffle(SB), X15
gradient:
	CMPQ CX, $12
	JB gradientDone
	MOVOU -4(AX), X1
	MOVOU X1, X2
	PUNPCKLBW X0, X1
	PUNPCKHBW X0, X2
	MOVOU 0(BX), X3
	MOVOU X3, X4
	PUNPCKLBW X0, X3
	PUNPCKHBW X0, X4
	MOVOU -4(BX), X5
	MOVOU X5, X6
	PUNPCKLBW X0, X5
	PUNPCKHBW X0, X6
	PADDW X3, X1
	PADDW X4, X2
	PSUBW X5, X1
	PSUBW X6, X2
	PACKUSWB X2, X1
	MOVOU 0(AX), X7
	PSUBB X1, X7
	PSHUFB X15, X7
	MOVQ X7, 0(DI)
	PSRLDQ $8, X7
	MOVQ X7, R8
	MOVL R8, 8(DI)
	ADDQ $16, AX
	ADDQ $16, BX
	ADDQ $12, DI
	SUBQ $12, CX
	JMP gradient
gradientDone:
	RET

// One RGB residual triplet -> BGR lanes, unused alpha zero.
DATA ·codecBGRTriplet+0(SB)/8, $0x8080808080000102
DATA ·codecBGRTriplet+8(SB)/8, $0x8080808080808080
GLOBL ·codecBGRTriplet(SB), RODATA|NOPTR, $16

// Inverse clipped gradient. The decoded first pixel is supplied by Go;
// iterate through all remaining complete four-byte residual loads (the last
// triplet is decoded in Go). 3 independent color channels use saturating
// 16-bit prediction and modulo byte addition without changing the wire.
TEXT ·decodeGradientRowSSSE3(SB), NOSPLIT, $0-72
	MOVQ row_base+0(FP), DI
	MOVQ row_len+8(FP), CX
	MOVQ prev_base+24(FP), AX
	MOVQ residual_base+48(FP), BX
	SHRQ $2, CX
	SUBQ $2, CX
	JLE invGradientDone
	PXOR X0, X0
	MOVOU ·codecBGRTriplet(SB), X15
	MOVL 0(AX), R8
	MOVQ R8, X1
	PUNPCKLBW X0, X1
	MOVL 0(DI), R8
	MOVQ R8, X2
	PUNPCKLBW X0, X2
	ADDQ $4, AX
	ADDQ $4, DI
	ADDQ $3, BX
invGradientLoop:
	MOVL 0(AX), R8
	MOVQ R8, X3
	PUNPCKLBW X0, X3
	MOVOU X3, X4
	PADDW X3, X2
	PSUBW X1, X2
	PACKUSWB X0, X2
	MOVL 0(BX), R8
	MOVQ R8, X5
	PSHUFB X15, X5
	PADDB X5, X2
	MOVQ X2, R8
	ORL $0xff000000, R8
	MOVL R8, 0(DI)
	PUNPCKLBW X0, X2
	MOVOU X4, X1
	ADDQ $4, AX
	ADDQ $4, DI
	ADDQ $3, BX
	DECQ CX
	JNZ invGradientLoop
invGradientDone:
	RET

DATA ·codecExpandBGRShuffle+0(SB)/8, $0x8005040380020100
DATA ·codecExpandBGRShuffle+8(SB)/8, $0x800b0a0980080706
GLOBL ·codecExpandBGRShuffle(SB), RODATA|NOPTR, $16
DATA ·codecExpandAlpha+0(SB)/8, $0xff000000ff000000
DATA ·codecExpandAlpha+8(SB)/8, $0xff000000ff000000
GLOBL ·codecExpandAlpha(SB), RODATA|NOPTR, $16

// Four BGR pixels to BGRA; read exactly twelve input bytes.
TEXT ·expandBGR24SSSE3(SB), NOSPLIT, $0-48
	MOVQ dst_base+0(FP), DI
	MOVQ src_base+24(FP), AX
	MOVQ src_len+32(FP), CX
	MOVOU ·codecExpandBGRShuffle(SB), X0
	MOVOU ·codecExpandAlpha(SB), X2
expandBgr:
	CMPQ CX, $12
	JB expandBgrDone
	MOVQ 0(AX), X1
	MOVL 8(AX), R8
	MOVD R8, X3
	PSLLDQ $8, X3
	POR X3, X1
	PSHUFB X0, X1
	POR X2, X1
	MOVOU X1, 0(DI)
	ADDQ $12, AX
	ADDQ $16, DI
	SUBQ $12, CX
	JMP expandBgr
expandBgrDone:
	RET

// Sixteen BGRA pixels -> three full RGB/BGR vectors, avoiding two tiny
// stores per four-pixel group. Only complete 64-byte groups are passed.
TEXT ·pack24BulkSSSE3(SB),NOSPLIT,$0-56
 MOVQ dst_base+0(FP),DI
 MOVQ src_base+24(FP),AX
 MOVQ src_len+32(FP),CX
 MOVQ rgb+48(FP),R8
 TESTQ R8,R8
 JZ bulkBGR
 MOVOU ·codecRGBShuffle(SB),X0
 JMP bulkPack
bulkBGR:
 MOVOU ·codecBGRShuffle(SB),X0
bulkPack:
 TESTQ CX,CX
 JZ bulkPackDone
 MOVOU 0(AX),X1
 MOVOU 16(AX),X2
 MOVOU 32(AX),X3
 MOVOU 48(AX),X4
 PSHUFB X0,X1
 PSHUFB X0,X2
 PSHUFB X0,X3
 PSHUFB X0,X4
 MOVOU X2,X5
 PSLLDQ $12,X5
 POR X5,X1
 MOVOU X3,X5
 PSLLDQ $8,X5
 PSRLDQ $4,X2
 POR X5,X2
 PSRLDQ $8,X3
 PSLLDQ $4,X4
 POR X4,X3
 MOVOU X1,0(DI)
 MOVOU X2,16(DI)
 MOVOU X3,32(DI)
 ADDQ $64,AX
 ADDQ $48,DI
 SUBQ $64,CX
 JMP bulkPack
bulkPackDone:
 RET

// Three full input vectors -> sixteen exact opaque BGRA pixels.
TEXT ·expandBGR24BulkSSSE3(SB),NOSPLIT,$0-48
 MOVQ dst_base+0(FP),DI
 MOVQ src_base+24(FP),AX
 MOVQ src_len+32(FP),CX
 MOVOU ·codecExpandBGRShuffle(SB),X0
 MOVOU ·codecExpandAlpha(SB),X7
bulkExpand:
 TESTQ CX,CX
 JZ bulkExpandDone
 MOVOU 0(AX),X1
 MOVOU 16(AX),X2
 MOVOU 32(AX),X3
 MOVOU X1,X4
 PSRLDQ $12,X4
 MOVOU X2,X5
 PSLLDQ $4,X5
 POR X5,X4
 MOVOU X2,X5
 PSRLDQ $8,X5
 MOVOU X3,X6
 PSLLDQ $8,X6
 POR X6,X5
 PSRLDQ $4,X3
 PSHUFB X0,X1
 PSHUFB X0,X4
 PSHUFB X0,X5
 PSHUFB X0,X3
 POR X7,X1
 POR X7,X4
 POR X7,X5
 POR X7,X3
 MOVOU X1,0(DI)
 MOVOU X4,16(DI)
 MOVOU X5,32(DI)
 MOVOU X3,48(DI)
 ADDQ $48,AX
 ADDQ $64,DI
 SUBQ $48,CX
 JMP bulkExpand
bulkExpandDone:
 RET
