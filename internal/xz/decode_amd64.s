//go:build !purego

// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

#include "go_asm.h"
#include "textflag.h"

// This is decodeChunkGo's loop. Bits that are hard to predict are decoded with
// conditional moves, which the Go compiler does not generate for it.
//
// Registers kept throughout:
//	SI  next input byte      DI  next output byte
//	R8  range                R9  code
//	R13 model                R14 state (0 to 11)
//	R15 *loopState
// Tree decoding uses BX for the tree, DX for the symbol and AX for the
// current probability. The others are temporary.

// NORM reads a byte if the range is below 1<<24. Clobbers CX.
#define NORM \
	CMPL	R8, $0x1000000; \
	JCC	6(PC); \
	MOVBLZX	(SI), CX; \
	SHLL	$8, R8; \
	SHLL	$8, R9; \
	ORL	CX, R9; \
	INCQ	SI

// BIT compares the code with the bound for the probability at R10. The bit is
// 0 if the carry flag is set. UPD0 or UPD1 must follow on the respective path.
// Sets AX to the probability and CX to the bound.
#define BIT \
	MOVWLZX	(R10), AX; \
	MOVL	R8, CX; \
	SHRL	$11, CX; \
	IMULL	AX, CX; \
	CMPL	R9, CX

#define UPD0 \
	MOVL	CX, R8; \
	MOVL	$2048, CX; \
	SUBL	AX, CX; \
	SHRL	$5, CX; \
	ADDL	CX, AX; \
	MOVW	AX, (R10); \
	NORM

#define UPD1 \
	SUBL	CX, R8; \
	SUBL	CX, R9; \
	MOVL	AX, CX; \
	SHRL	$5, CX; \
	SUBL	CX, AX; \
	MOVW	AX, (R10); \
	NORM

// TREEBIT decodes a bit with the probability AX of symbol DX and loads both
// candidates for the next one in the meantime. Clobbers CX, R10, R11, R12.
#define TREEBIT \
	MOVWLZX	(BX)(DX*4), R12; \
	MOVWLZX	2(BX)(DX*4), R11; \
	MOVL	R8, CX; \
	SHRL	$11, R8; \
	IMULL	AX, R8; \
	MOVL	R9, R10; \
	SUBL	R8, CX; \
	SUBL	R8, R9; \
	CMOVLCS	R10, R9; \
	CMOVLCC	CX, R8; \
	CMOVLCC	R11, R12; \
	LEAL	-2017(AX), CX; \
	CMOVLCC	AX, CX; \
	LEAL	1(DX)(DX*1), R10; \
	SBBL	$0, R10; \
	SARL	$5, CX; \
	SUBL	CX, AX; \
	MOVW	AX, (BX)(DX*2); \
	MOVL	R10, DX; \
	MOVL	R12, AX; \
	NORM

// LASTBIT is TREEBIT without loading the next probability. Clobbers CX, R10.
#define LASTBIT \
	MOVL	R8, CX; \
	SHRL	$11, R8; \
	IMULL	AX, R8; \
	MOVL	R9, R10; \
	SUBL	R8, CX; \
	SUBL	R8, R9; \
	CMOVLCS	R10, R9; \
	CMOVLCC	CX, R8; \
	LEAL	-2017(AX), CX; \
	CMOVLCC	AX, CX; \
	LEAL	1(DX)(DX*1), R10; \
	SBBL	$0, R10; \
	SARL	$5, CX; \
	SUBL	CX, AX; \
	MOVW	AX, (BX)(DX*2); \
	MOVL	R10, DX; \
	NORM

// TREESTART begins a tree at BX.
#define TREESTART \
	MOVL	$1, DX; \
	MOVWLZX	2(BX), AX

// REVBIT decodes a bit of a reverse tree and adds it to R11 with weight
// 1<<shift. Clobbers AX, CX, R10.
#define REVBIT(shift) \
	MOVWLZX	(BX)(DX*2), AX; \
	LASTBIT; \
	MOVL	DX, CX; \
	ANDL	$1, CX; \
	SHLL	$shift, CX; \
	ADDL	CX, R11

// MATCHEDBIT decodes a bit of a literal following a match. R12 holds the match
// byte shifted left by the number of decoded bits, R11 is 0x100 until a
// decoded bit differs from the match byte, then 0. Clobbers AX, CX, R10, R13
// and R14.
#define MATCHEDBIT \
	ADDL	R12, R12; \
	MOVL	R11, CX; \
	ANDL	R12, CX; \
	LEAL	(R11)(CX*1), R10; \
	ADDL	DX, R10; \
	LEAQ	(BX)(R10*2), R10; \
	MOVWLZX	(R10), AX; \
	XORL	CX, R11; \
	MOVL	R8, R14; \
	SHRL	$11, R8; \
	IMULL	AX, R8; \
	MOVL	R9, R13; \
	SUBL	R8, R14; \
	SUBL	R8, R9; \
	CMOVLCS	R13, R9; \
	CMOVLCC	R14, R8; \
	CMOVLCC	CX, R11; \
	LEAL	-2017(AX), CX; \
	CMOVLCC	AX, CX; \
	LEAL	1(DX)(DX*1), DX; \
	SBBL	$0, DX; \
	SARL	$5, CX; \
	SUBL	CX, AX; \
	MOVW	AX, (R10); \
	NORM

// DECODELEN decodes a length with the lenModel at R12 to DX. R11 is posState.
#define DECODELEN(low, mid, done) \
	LEAQ	lenModel_choice(R12), R10; \
	BIT; \
	JCS	low; \
	UPD1; \
	LEAQ	lenModel_choice2(R12), R10; \
	BIT; \
	JCS	mid; \
	UPD1; \
	LEAQ	lenModel_high(R12), BX; \
	TREESTART; \
	TREEBIT; \
	TREEBIT; \
	TREEBIT; \
	TREEBIT; \
	TREEBIT; \
	TREEBIT; \
	TREEBIT; \
	LASTBIT; \
	SUBL	$(256-16-2), DX; \
	JMP	done; \
low: \
	UPD0; \
	SHLL	$4, R11; \
	LEAQ	lenModel_low(R12)(R11*1), BX; \
	TREESTART; \
	TREEBIT; \
	TREEBIT; \
	LASTBIT; \
	SUBL	$(8-2), DX; \
	JMP	done; \
mid: \
	UPD0; \
	SHLL	$4, R11; \
	LEAQ	lenModel_mid(R12)(R11*1), BX; \
	TREESTART; \
	TREEBIT; \
	TREEBIT; \
	LASTBIT; \
	ADDL	$2, DX; \
done:

// SETSTATE sets the state to a if it is below 7, else to b.
#define SETSTATE(a, b) \
	MOVL	$a, AX; \
	MOVL	$b, CX; \
	CMPL	R14, $7; \
	MOVL	CX, R14; \
	CMOVLCS	AX, R14

// func decodeLoop(s *loopState) bool
TEXT ·decodeLoop(SB), NOSPLIT, $0-9
	MOVQ	s+0(FP), R15
	MOVQ	loopState_in(R15), SI
	MOVQ	loopState_out(R15), DI
	MOVL	loopState_rng(R15), R8
	MOVL	loopState_code(R15), R9
	MOVQ	loopState_model(R15), R13
	MOVL	loopState_state(R15), R14

loop:
	CMPQ	DI, loopState_outEnd(R15)
	JCC	finished
	CMPQ	SI, loopState_inEnd(R15)
	JHI	corrupt

	MOVQ	DI, R12
	SUBQ	loopState_origin(R15), R12
	MOVL	R12, R11
	ANDL	loopState_posMask(R15), R11

	MOVL	R14, R10
	SHLL	$4, R10
	ADDL	R11, R10
	LEAQ	model_isMatch(R13)(R10*2), R10
	BIT
	JCC	match

	// literal
	UPD0
	MOVL	loopState_lc(R15), CX
	ANDL	loopState_lpMask(R15), R12
	SHLL	CX, R12
	MOVBLZX	-1(DI), AX
	SHLL	CX, AX
	SHRL	$8, AX
	ORL	R12, AX
	IMULQ	$0x600, AX
	LEAQ	model_literal(R13)(AX*1), BX
	CMPL	R14, $7
	JCC	matched

	TREESTART
	TREEBIT
	TREEBIT
	TREEBIT
	TREEBIT
	TREEBIT
	TREEBIT
	TREEBIT
	LASTBIT
	MOVB	DX, (DI)
	INCQ	DI
	XORL	AX, AX
	SUBL	$3, R14
	CMOVLCS	AX, R14
	JMP	loop

matched:
	MOVL	R14, loopState_state(R15)
	MOVL	loopState_rep0(R15), AX
	MOVQ	DI, R10
	SUBQ	AX, R10
	MOVBLZX	-1(R10), R12
	MOVL	$0x100, R11
	MOVL	$1, DX
	MATCHEDBIT
	MATCHEDBIT
	MATCHEDBIT
	MATCHEDBIT
	MATCHEDBIT
	MATCHEDBIT
	MATCHEDBIT
	MATCHEDBIT
	MOVB	DX, (DI)
	INCQ	DI
	MOVQ	loopState_model(R15), R13
	MOVL	loopState_state(R15), AX
	LEAL	-3(AX), R14
	LEAL	-6(AX), CX
	CMPL	AX, $10
	CMOVLCC	CX, R14
	JMP	loop

match:
	UPD1
	LEAQ	model_isRep(R13)(R14*2), R10
	BIT
	JCC	rep

	// match with a new distance
	UPD0
	MOVL	loopState_rep2(R15), AX
	MOVL	loopState_rep1(R15), CX
	MOVL	AX, loopState_rep3(R15)
	MOVL	loopState_rep0(R15), AX
	MOVL	CX, loopState_rep2(R15)
	MOVL	AX, loopState_rep1(R15)
	SETSTATE(7, 10)
	LEAQ	model_matchLen(R13), R12
	DECODELEN(matchLow, matchMid, matchLenDone)
	MOVL	DX, loopState_length(R15)

	// distance slot
	SUBL	$2, DX
	MOVL	$3, AX
	CMPL	DX, AX
	CMOVLHI	AX, DX
	SHLL	$7, DX
	LEAQ	model_posSlot(R13)(DX*1), BX
	TREESTART
	TREEBIT
	TREEBIT
	TREEBIT
	TREEBIT
	TREEBIT
	LASTBIT
	SUBL	$64, DX
	MOVL	DX, R11
	CMPL	DX, $4
	JCS	distanceDone

	MOVL	DX, R12
	SHRL	$1, R12
	DECL	R12                 // number of bits after the first two
	ANDL	$1, R11
	ORL	$2, R11
	CMPL	DX, $14
	JCC	direct

	// 1 to 5 bits from a reverse tree
	SHLL	$6, DX
	LEAQ	model_posSpecial(R13)(DX*1), BX
	MOVL	R12, CX
	SHLL	CX, R11
	MOVL	$1, AX
	SHLL	CX, AX
	MOVL	AX, loopState_bits(R15)
	MOVL	$1, DX
	MOVL	$1, R12

special:
	MOVWLZX	(BX)(DX*2), AX
	LASTBIT
	MOVL	DX, CX
	ANDL	$1, CX
	NEGL	CX
	ANDL	R12, CX
	ADDL	CX, R11
	ADDL	R12, R12
	CMPL	R12, loopState_bits(R15)
	JCS	special
	JMP	distanceDone

direct:
	SUBL	$4, R12

directBit:
	SHRL	$1, R8
	MOVL	R9, R10
	SUBL	R8, R9
	CMOVLCS	R10, R9
	LEAL	1(R11)(R11*1), R11
	SBBL	$0, R11
	NORM
	DECL	R12
	JNE	directBit

	SHLL	$4, R11
	// The distance is known up to 15 bytes; get the data on its way.
	MOVQ	DI, R10
	SUBQ	R11, R10
	PREFETCHT0	-1(R10)
	LEAQ	model_posAlign(R13), BX
	MOVL	$1, DX
	REVBIT(0)
	REVBIT(1)
	REVBIT(2)
	REVBIT(3)

distanceDone:
	MOVL	R11, loopState_rep0(R15)
	MOVL	R11, AX
	MOVL	loopState_length(R15), DX

copyMatch:
	// AX is the distance less one, DX the length.
	MOVQ	DI, CX
	SUBQ	loopState_outStart(R15), CX
	CMPQ	AX, CX
	JCC	corrupt
	CMPQ	AX, loopState_dictSize(R15)
	JCC	corrupt
	MOVQ	loopState_outEnd(R15), CX
	SUBQ	DI, CX
	CMPQ	DX, CX
	JHI	corrupt

	MOVQ	DI, R10
	SUBQ	AX, R10
	DECQ	R10                 // source
	LEAQ	(DI)(DX*1), R12     // end
	CMPQ	AX, $15
	JCS	overlap

copy16:
	MOVOU	(R10), X0
	MOVOU	X0, (DI)
	ADDQ	$16, R10
	ADDQ	$16, DI
	CMPQ	DI, R12
	JCS	copy16
	MOVQ	R12, DI
	JMP	loop

overlap:
	// Write 16 bytes one by one. From then on the smallest multiple of the
	// distance that is at least 16 works as distance, too.
	LEAQ	1(AX), BX
	MOVQ	BX, DX
	MOVL	$16, CX

overlapByte:
	MOVB	(R10), AX
	MOVB	AX, (DI)
	INCQ	R10
	INCQ	DI
	DECL	CX
	JNE	overlapByte
	CMPQ	DI, R12
	JCC	overlapDone

overlapMultiple:
	CMPQ	DX, $16
	JCC	overlapRest
	ADDQ	BX, DX
	JMP	overlapMultiple

overlapRest:
	MOVQ	DI, R10
	SUBQ	DX, R10
	JMP	copy16

overlapDone:
	MOVQ	R12, DI
	JMP	loop

rep:
	UPD1
	LEAQ	model_isRepG0(R13)(R14*2), R10
	BIT
	JCC	repOther
	UPD0
	MOVL	R14, R10
	SHLL	$4, R10
	ADDL	R11, R10
	LEAQ	model_isRep0Long(R13)(R10*2), R10
	BIT
	JCC	rep0Long

	// a single byte at the last distance
	UPD0
	SETSTATE(9, 11)
	MOVL	loopState_rep0(R15), AX
	MOVL	$1, DX
	JMP	copyMatch

rep0Long:
	UPD1
	JMP	repLength

repOther:
	UPD1
	LEAQ	model_isRepG1(R13)(R14*2), R10
	BIT
	JCC	repOther2
	UPD0
	MOVL	loopState_rep0(R15), AX
	MOVL	loopState_rep1(R15), CX
	MOVL	AX, loopState_rep1(R15)
	MOVL	CX, loopState_rep0(R15)
	JMP	repLength

repOther2:
	UPD1
	LEAQ	model_isRepG2(R13)(R14*2), R10
	BIT
	JCC	repOther3
	UPD0
	MOVL	loopState_rep2(R15), AX
	JMP	repRotate

repOther3:
	UPD1
	MOVL	loopState_rep3(R15), AX
	MOVL	loopState_rep2(R15), CX
	MOVL	CX, loopState_rep3(R15)

repRotate:
	MOVL	loopState_rep1(R15), CX
	MOVL	CX, loopState_rep2(R15)
	MOVL	loopState_rep0(R15), CX
	MOVL	CX, loopState_rep1(R15)
	MOVL	AX, loopState_rep0(R15)

repLength:
	SETSTATE(8, 11)
	LEAQ	model_repLen(R13), R12
	DECODELEN(repLow, repMid, repLenDone)
	MOVL	loopState_rep0(R15), AX
	JMP	copyMatch

finished:
	MOVB	$1, ret+8(FP)
	JMP	save

corrupt:
	MOVB	$0, ret+8(FP)

save:
	MOVQ	SI, loopState_in(R15)
	MOVQ	DI, loopState_out(R15)
	MOVL	R8, loopState_rng(R15)
	MOVL	R9, loopState_code(R15)
	MOVL	R14, loopState_state(R15)
	RET
