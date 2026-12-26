//go:build amd64 && !purego

#include "textflag.h"

// Four complete 32-bit lanes per packed selector byte.
// First and second source slices are full validated rows; no speculative
// source or literal read crosses a row or literal buffer boundary.
TEXT ·applySelectorRowSSE2(SB), NOSPLIT, $0-136
 MOVQ dst_base+0(FP), DI
 MOVQ first_base+24(FP), AX
 MOVQ second_base+48(FP), BX
 MOVQ mask_base+72(FP), R8
 MOVQ mask_len+80(FP), CX
 MOVQ values_base+96(FP), R9
 MOVQ bpp+120(FP), R10
 LEAQ ·selectorSecondMask(SB), R11
next:
 TESTQ CX,CX
 JZ done
 MOVBLZX (R8), R12
 TESTL R12,R12
 JZ first
 CMPL R12,$0x55
 JE second
 CMPL R12,$0xaa
 JE literal
 MOVQ R12,R13
 SHLQ $4,R13
 MOVOU (AX),X0
 MOVOU (BX),X1
 MOVOU (R11)(R13*1),X2
 PAND X2,X1
 PANDN X0,X2
 POR X1,X2
 MOVOU X2,(DI)
literal:
 ANDL $0xaa,R12
 TESTL R12,R12
 JZ advance
litloop:
 BSFL R12,SI
 SHRQ $1,SI
 SHLQ $2,SI
 CMPQ R10,$4
 JE literal4
 MOVWLZX (R9),DX
 MOVBLZX 2(R9),R15
 SHLL $16,R15
 ORL R15,DX
 ORL $0xff000000,DX
 MOVL DX,(DI)(SI*1)
 ADDQ $3,R9
 JMP litnext
literal4:
 MOVL (R9),DX
 MOVL DX,(DI)(SI*1)
 ADDQ $4,R9
litnext:
 LEAL -1(R12),DX
 ANDL DX,R12
 JNZ litloop
 JMP advance
first:
 MOVOU (AX),X0
 MOVOU X0,(DI)
 JMP advance
second:
 MOVOU (BX),X0
 MOVOU X0,(DI)
advance:
 ADDQ $16,DI
 ADDQ $16,AX
 ADDQ $16,BX
 INCQ R8
 DECQ CX
 JMP next
done:
 SUBQ values_base+96(FP),R9
 MOVQ R9,consumed+128(FP)
 RET
