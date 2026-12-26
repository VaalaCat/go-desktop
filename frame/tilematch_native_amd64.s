//go:build amd64 && !purego

#include "textflag.h"

// Compare exactly 128 accessible bytes per row. The result is an exact
// proof, not a hash or early-sampling approximation.
TEXT ·equalTile128AVX2(SB), NOSPLIT, $0-73
 MOVQ a_base+0(FP),AX
 MOVQ b_base+24(FP),BX
 MOVQ strideA+48(FP),R8
 MOVQ strideB+56(FP),R9
 MOVQ rows+64(FP),CX
next:
 TESTQ CX,CX
 JZ equal
 VMOVDQU 0(AX),Y0
 VMOVDQU 32(AX),Y1
 VMOVDQU 64(AX),Y2
 VMOVDQU 96(AX),Y3
 VPXOR 0(BX),Y0,Y0
 VPXOR 32(BX),Y1,Y1
 VPXOR 64(BX),Y2,Y2
 VPXOR 96(BX),Y3,Y3
 VPOR Y0,Y1,Y0
 VPOR Y2,Y3,Y2
 VPOR Y2,Y0,Y0
 VPTEST Y0,Y0
 JNZ different
 ADDQ R8,AX
 ADDQ R9,BX
 DECQ CX
 JMP next
equal:
 MOVB $1,ret+72(FP)
 VZEROUPPER
 RET
different:
 MOVB $0,ret+72(FP)
 VZEROUPPER
 RET
