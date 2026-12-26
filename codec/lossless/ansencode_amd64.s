//go:build amd64 && !purego

#include "textflag.h"

// Each symbol may emit at most one 16-bit word; Go supplies 2*n scratch.
// The reverse write is nevertheless bounded independently. Each symbol
// descriptor occupies 16 bytes: start, limit, reciprocal, complement,
// shift. BMI2 shifts avoid storing CL or branching on a frequency.
#define ENCODE_RENORM(S,L) \
 DECQ SI; \
 MOVBLZX (SI),R13; \
 SHLQ $4,R13; \
 ADDQ R8,R13; \
 CMPL S,4(R13); \
 JB L; \
 SUBQ $2,DI; \
 CMPQ DI,BX; \
 JB bad; \
 MOVW S,(DI); \
 SHRL $16,S
#define ENCODE_STEP(S) \
 MOVL 8(R13),DX; \
 MOVL S,AX; \
 IMULQ DX,AX; \
 MOVBLZX 14(R13),R15; \
 SHRXQ R15,AX,AX; \
 MOVWLZX 12(R13),DX; \
 IMULL DX,AX; \
 ADDL 0(R13),S; \
 ADDL AX,S
TEXT ·encodeANSLanesBMI2(SB), NOSPLIT, $0-72
 MOVQ plane_base+0(FP),SI
 MOVQ plane_len+8(FP),CX
 ADDQ CX,SI
 MOVQ scratch_base+24(FP),BX
 MOVQ scratch_len+32(FP),DI
 ADDQ BX,DI
 MOVQ table+48(FP),R8
 MOVL $32768,R9
 MOVL $32768,R10
 MOVL $32768,R11
 MOVL $32768,R12
 MOVQ CX,DX
 ANDQ $3,DX
 CMPQ DX,$3
 JE tail3
 CMPQ DX,$2
 JE tail2
 TESTQ DX,DX
 JNZ tail1
 JMP groups
tail3:
 ENCODE_RENORM(R11,tail3step)
tail3step:
 ENCODE_STEP(R11)
 DECQ CX
tail2:
 ENCODE_RENORM(R10,tail2step)
tail2step:
 ENCODE_STEP(R10)
 DECQ CX
tail1:
 ENCODE_RENORM(R9,tail1step)
tail1step:
 ENCODE_STEP(R9)
 DECQ CX
groups:
 TESTQ CX,CX
 JZ done
 ENCODE_RENORM(R12,lane3)
lane3:
 ENCODE_STEP(R12)
 ENCODE_RENORM(R11,lane2)
lane2:
 ENCODE_STEP(R11)
 ENCODE_RENORM(R10,lane1)
lane1:
 ENCODE_STEP(R10)
 ENCODE_RENORM(R9,lane0)
lane0:
 ENCODE_STEP(R9)
 SUBQ $4,CX
 JMP groups
done:
 MOVQ states+56(FP),AX
 MOVL R9,0(AX)
 MOVL R10,4(AX)
 MOVL R11,8(AX)
 MOVL R12,12(AX)
 SUBQ BX,DI
 MOVQ DI,ret+64(FP)
 RET
bad:
 MOVQ $-1,ret+64(FP)
 RET
