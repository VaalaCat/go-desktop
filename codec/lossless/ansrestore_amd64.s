//go:build amd64 && !purego

#include "textflag.h"

DATA ·ansSignBias+0(SB)/8,$0x8080808080808080
DATA ·ansSignBias+8(SB)/8,$0x8080808080808080
GLOBL ·ansSignBias(SB),RODATA|NOPTR,$16
DATA ·ansLSBMask+0(SB)/8,$0x0101010101010101
DATA ·ansLSBMask+8(SB)/8,$0x0101010101010101
GLOBL ·ansLSBMask(SB),RODATA|NOPTR,$16

// Invert G, R-G, B-avgSigned(R,G). Signed floor-average uses an
// unsigned rounded-up average of biased bytes minus the odd-sum bit.
// Shuffle the three complete sixteen-byte planes into 48 RGB bytes.
#define MERGE(O,M) \
 MOVOU X1,X5; \
 MOVOU X0,X6; \
 MOVOU X2,X7; \
 PSHUFB M(R8),X5; \
 PSHUFB (M+16)(R8),X6; \
 PSHUFB (M+32)(R8),X7; \
 POR X6,X5; \
 POR X7,X5; \
 MOVOU X5,O(DI)
TEXT ·restoreResidualSSSE3(SB),NOSPLIT,$0-96
 MOVQ dst_base+0(FP),DI
 MOVQ g_base+24(FP),AX
 MOVQ r_base+48(FP),BX
 MOVQ b_base+72(FP),SI
 MOVQ g_len+32(FP),CX
 LEAQ ·residualMergeMasks(SB),R8
 MOVOU ·ansSignBias(SB),X14
 MOVOU ·ansLSBMask(SB),X15
groups:
 TESTQ CX,CX
 JZ done
 MOVOU (AX),X0
 MOVOU (BX),X1
 PADDB X0,X1
 MOVOU (SI),X2
 MOVOU X1,X3
 MOVOU X0,X4
 PXOR X14,X3
 PXOR X14,X4
 MOVOU X3,X8
 PXOR X4,X8
 PAND X15,X8
 PAVGB X4,X3
 PSUBB X8,X3
 PXOR X14,X3
 PADDB X3,X2
 MERGE(0,0)
 MERGE(16,48)
 MERGE(32,96)
 ADDQ $16,AX
 ADDQ $16,BX
 ADDQ $16,SI
 ADDQ $48,DI
 SUBQ $16,CX
 JMP groups
done:
 RET
