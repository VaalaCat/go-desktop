//go:build amd64 && !purego

#include "textflag.h"

// SSE2 baseline: two vectors cover eight exactly compared BGRA pixels.
// Compare whole 32-bit lanes, extract equality bits and invert them.
TEXT ·sparseRowMaskAMD64(SB), NOSPLIT, $0-72
 MOVQ dst_base+0(FP), DI
 MOVQ dst_len+8(FP), CX
 MOVQ a_base+24(FP), AX
 MOVQ b_base+48(FP), BX
loop:
 TESTQ CX,CX
 JZ done
 MOVOU 0(AX),X0
 MOVOU 16(AX),X1
 MOVOU 0(BX),X2
 MOVOU 16(BX),X3
 PCMPEQL X2,X0
 PCMPEQL X3,X1
 MOVMSKPS X0,R8
 MOVMSKPS X1,R9
 SHLQ $4,R9
 ORQ R9,R8
 XORQ $255,R8
 MOVB R8,0(DI)
 ADDQ $32,AX
 ADDQ $32,BX
 INCQ DI
 DECQ CX
 JMP loop
done:
 RET

// AVX2 compares eight full BGRA pixels per instruction, with four
// independent groups per loop. The tail still reads only complete groups.
TEXT ·sparseRowMaskAVX2(SB), NOSPLIT, $0-72
 MOVQ dst_base+0(FP), DI
 MOVQ dst_len+8(FP), CX
 MOVQ a_base+24(FP), AX
 MOVQ b_base+48(FP), BX
avxblocks:
 CMPQ CX,$4
 JB avxtail
 VMOVDQU 0(AX),Y0
 VMOVDQU 32(AX),Y1
 VMOVDQU 64(AX),Y2
 VMOVDQU 96(AX),Y3
 VPCMPEQD 0(BX),Y0,Y0
 VPCMPEQD 32(BX),Y1,Y1
 VPCMPEQD 64(BX),Y2,Y2
 VPCMPEQD 96(BX),Y3,Y3
 VMOVMSKPS Y0,R8
 VMOVMSKPS Y1,R9
 VMOVMSKPS Y2,R10
 VMOVMSKPS Y3,R11
 XORL $255,R8
 XORL $255,R9
 XORL $255,R10
 XORL $255,R11
 SHLQ $8,R9
 SHLQ $16,R10
 SHLQ $24,R11
 ORQ R9,R8
 ORQ R10,R8
 ORQ R11,R8
 MOVL R8,0(DI)
 ADDQ $128,AX
 ADDQ $128,BX
 ADDQ $4,DI
 SUBQ $4,CX
 JMP avxblocks
avxtail:
 TESTQ CX,CX
 JZ avxdone
 VMOVDQU 0(AX),Y0
 VPCMPEQD 0(BX),Y0,Y0
 VMOVMSKPS Y0,R8
 XORL $255,R8
 MOVB R8,0(DI)
 ADDQ $32,AX
 ADDQ $32,BX
 INCQ DI
 DECQ CX
 JMP avxtail
avxdone:
 VZEROUPPER
 RET
