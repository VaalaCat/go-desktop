//go:build amd64 && !purego

#include "textflag.h"

// The Go parser has validated the 4096-slot table and four starting
// states. Every renormalization word is checked against the input end;
// terminal states and exact consumption must match before success.
#define STEP(S, O) \
 MOVL S,R13; \
 ANDL $4095,R13; \
 MOVL (R8)(R13*4),R15; \
 MOVL R15,DX; \
 SHRL $24,DX; \
 MOVB DX,O(DI); \
 MOVL R15,DX; \
 SHRL $12,DX; \
 ANDL $4095,DX; \
 SHRL $12,S; \
 IMULL DX,S; \
 ANDL $4095,R15; \
 ADDL R15,S
#define RENORM(S, L) \
 CMPL S,$32768; \
 JAE L; \
 LEAQ 2(SI),DX; \
 CMPQ DX,BX; \
 JA bad; \
 MOVWLZX (SI),DX; \
 SHLL $16,S; \
 ORL DX,S; \
 ADDQ $2,SI; \
 CMPL S,$32768; \
 JB bad
TEXT ·decodeANSLanesAMD64(SB), NOSPLIT, $0-65
 MOVQ dst_base+0(FP),DI
 MOVQ dst_len+8(FP),CX
 MOVQ data_base+24(FP),SI
 MOVQ data_len+32(FP),BX
 ADDQ SI,BX
 MOVQ table+48(FP),R8
 MOVQ states+56(FP),AX
 MOVL 0(AX),R9
 MOVL 4(AX),R10
 MOVL 8(AX),R11
 MOVL 12(AX),R12
groups:
 CMPQ CX,$4
 JB tail
 STEP(R9,0)
 STEP(R10,1)
 STEP(R11,2)
 STEP(R12,3)
 RENORM(R9,ren1)
ren1:
 RENORM(R10,ren2)
ren2:
 RENORM(R11,ren3)
ren3:
 RENORM(R12,ren4)
ren4:
 ADDQ $4,DI
 SUBQ $4,CX
 JMP groups
tail:
 TESTQ CX,CX
 JZ finish
 STEP(R9,0)
 RENORM(R9,tail1)
tail1:
 CMPQ CX,$1
 JE finish
 STEP(R10,1)
 RENORM(R10,tail2)
tail2:
 CMPQ CX,$2
 JE finish
 STEP(R11,2)
 RENORM(R11,finish)
finish:
 CMPQ SI,BX
 JNE bad
 CMPL R9,$32768
 JNE bad
 CMPL R10,$32768
 JNE bad
 CMPL R11,$32768
 JNE bad
 CMPL R12,$32768
 JNE bad
 MOVB $1,ret+64(FP)
 RET
bad:
 MOVB $0,ret+64(FP)
 RET
