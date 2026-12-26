//go:build amd64 && !purego

#include "textflag.h"

// func opaqueSSE2(row []byte)
// In-place BGRA alpha normalization. Only reads/writes complete pixels within
// len(row). MOVOU is safe for unaligned borrowed or owned CPU memory.
TEXT ·opaqueSSE2(SB), NOSPLIT, $0-24
	MOVQ row_base+0(FP), AX
	MOVQ row_len+8(FP), CX
	PCMPEQB X0, X0
	PSLLL $24, X0
loop64:
	CMPQ CX, $64
	JB loop16
	MOVOU 0(AX), X1
	MOVOU 16(AX), X2
	MOVOU 32(AX), X3
	MOVOU 48(AX), X4
	POR X0, X1
	POR X0, X2
	POR X0, X3
	POR X0, X4
	MOVOU X1, 0(AX)
	MOVOU X2, 16(AX)
	MOVOU X3, 32(AX)
	MOVOU X4, 48(AX)
	ADDQ $64, AX
	SUBQ $64, CX
	JMP loop64
loop16:
	CMPQ CX, $16
	JB loop4
	MOVOU 0(AX), X1
	POR X0, X1
	MOVOU X1, 0(AX)
	ADDQ $16, AX
	SUBQ $16, CX
	JMP loop16
loop4:
	CMPQ CX, $4
	JB done
	ORL $0xff000000, 0(AX)
	ADDQ $4, AX
	SUBQ $4, CX
	JMP loop4
done:
	RET
