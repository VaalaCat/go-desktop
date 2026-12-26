//go:build amd64 && !purego

#include "textflag.h"

// All alpha bytes must be 255. Four vectors are intersected before
// extracting the every-fourth-byte equality mask. Reads stay within rows.
TEXT ·opaqueRowsAVX2(SB), NOSPLIT, $0-49
 MOVQ pixels_base+0(FP),AX
 MOVQ stride+24(FP),R8
 MOVQ rowBytes+32(FP),R9
 MOVQ rows+40(FP),R10
 VPCMPEQB Y4,Y4,Y4
row:
 TESTQ R10,R10
 JZ opaque
 MOVQ AX,DI
 MOVQ R9,CX
wide:
 CMPQ CX,$128
 JB groups
 VPCMPEQB 0(DI),Y4,Y0
 VPCMPEQB 32(DI),Y4,Y1
 VPCMPEQB 64(DI),Y4,Y2
 VPCMPEQB 96(DI),Y4,Y3
 VPAND Y1,Y0,Y0
 VPAND Y3,Y2,Y2
 VPAND Y2,Y0,Y0
 VPMOVMSKB Y0,DX
 ANDL $0x88888888,DX
 CMPL DX,$0x88888888
 JNE notopaque
 ADDQ $128,DI
 SUBQ $128,CX
 JMP wide
groups:
 CMPQ CX,$32
 JB tail
 VPCMPEQB (DI),Y4,Y0
 VPMOVMSKB Y0,DX
 ANDL $0x88888888,DX
 CMPL DX,$0x88888888
 JNE notopaque
 ADDQ $32,DI
 SUBQ $32,CX
 JMP groups
tail:
 TESTQ CX,CX
 JZ rowdone
 CMPB 3(DI),$255
 JNE notopaque
 ADDQ $4,DI
 SUBQ $4,CX
 JMP tail
rowdone:
 ADDQ R8,AX
 DECQ R10
 JMP row
opaque:
 MOVB $1,ret+48(FP)
 VZEROUPPER
 RET
notopaque:
 MOVB $0,ret+48(FP)
 VZEROUPPER
 RET
