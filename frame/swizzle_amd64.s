//go:build amd64 && !purego

#include "textflag.h"

DATA ·swapRBMask+0(SB)/8, $0x0704050603000102
DATA ·swapRBMask+8(SB)/8, $0x0f0c0d0e0b08090a
GLOBL ·swapRBMask(SB), RODATA|NOPTR, $16
DATA ·swapAlphaMask+0(SB)/8, $0xff000000ff000000
DATA ·swapAlphaMask+8(SB)/8, $0xff000000ff000000
GLOBL ·swapAlphaMask(SB), RODATA|NOPTR, $16

TEXT ·swapRedBlueSSSE3(SB), NOSPLIT, $0-56
	MOVQ dst_base+0(FP), DI
	MOVQ src_base+24(FP), AX
	MOVQ src_len+32(FP), CX
	MOVQ alpha+48(FP), R8
	MOVOU ·swapRBMask(SB), X0
	PXOR X1, X1
	TESTQ R8, R8
	JZ bulk
	MOVOU ·swapAlphaMask(SB), X1
bulk:
	CMPQ CX, $64
	JB tail
	MOVOU 0(AX), X2
	MOVOU 16(AX), X3
	MOVOU 32(AX), X4
	MOVOU 48(AX), X5
	PSHUFB X0, X2
	PSHUFB X0, X3
	PSHUFB X0, X4
	PSHUFB X0, X5
	POR X1, X2
	POR X1, X3
	POR X1, X4
	POR X1, X5
	MOVOU X2, 0(DI)
	MOVOU X3, 16(DI)
	MOVOU X4, 32(DI)
	MOVOU X5, 48(DI)
	ADDQ $64, AX
	ADDQ $64, DI
	SUBQ $64, CX
	JMP bulk
tail:
	CMPQ CX, $16
	JB done
	MOVOU (AX), X2
	PSHUFB X0, X2
	POR X1, X2
	MOVOU X2, (DI)
	ADDQ $16, AX
	ADDQ $16, DI
	SUBQ $16, CX
	JMP tail
done:
	RET
