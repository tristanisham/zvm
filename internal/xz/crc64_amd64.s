//go:build !goexperiment.simd && !purego

// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

#include "textflag.h"

// To fold a 128-bit block over n bits, its halves are multiplied by x^(n+63)
// and x^(n-1) modulo the polynomial, all with the bits in reverse order. The
// exponents are one lower than n+64 and n because the product of two reversed
// 64-bit values has 127 bits. xpow in crc64_simd.go computes these.
DATA ·fold512+0(SB)/8, $0x6ae3efbb9dd441f3
DATA ·fold512+8(SB)/8, $0x81f6054a7842df4
GLOBL ·fold512(SB), RODATA|NOPTR, $16
DATA ·fold128+0(SB)/8, $0xe05dd497ca393ae4
DATA ·fold128+8(SB)/8, $0xdabe95afc7875f40
GLOBL ·fold128(SB), RODATA|NOPTR, $16

// FOLD folds x by the constants in X8 and adds y. Clobbers X9.
#define FOLD(x, y) \
	VPCLMULQDQ	$0x00, X8, x, X9; \
	VPCLMULQDQ	$0x11, X8, x, x; \
	VPXOR	X9, x, x; \
	VPXOR	y, x, x

// func foldCRC64(state uint64, p []byte, rest *[16]byte)
TEXT ·foldCRC64(SB), NOSPLIT, $0-40
	VMOVQ	state+0(FP), X0
	MOVQ	p_base+8(FP), SI
	MOVQ	p_len+16(FP), CX
	MOVQ	rest+32(FP), DI
	VPXOR	(SI), X0, X0
	VMOVDQU	16(SI), X1
	VMOVDQU	32(SI), X2
	VMOVDQU	48(SI), X3
	VMOVDQU	·fold512(SB), X8

next:
	ADDQ	$64, SI
	SUBQ	$64, CX
	JEQ	combine
	FOLD(X0, (SI))
	FOLD(X1, 16(SI))
	FOLD(X2, 32(SI))
	FOLD(X3, 48(SI))
	JMP	next

combine:
	VMOVDQU	·fold128(SB), X8
	FOLD(X0, X1)
	FOLD(X0, X2)
	FOLD(X0, X3)
	VMOVDQU	X0, (DI)
	RET
