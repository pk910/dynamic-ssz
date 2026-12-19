// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

// Package dummyhash provides stand-in merkleization hashes of any chunk size
// for the tests of this module: SHA-512 cut or stretched to the chunk. They
// are no hash of any specification.
package dummyhash

import "crypto/sha512"

// Sum returns the hash of one pair of chunks: a chunk of half the size of
// pair. It is the SHA-512 digest of the pair, cut to the chunk size, and for
// a chunk past its 64 bytes continued with the digests of the pair followed
// by a counter byte.
func Sum(pair []byte) []byte {
	chunk := len(pair) / 2
	digest := sha512.Sum512(pair)
	out := append(make([]byte, 0, chunk+sha512.Size), digest[:]...)
	for block := byte(1); len(out) < chunk; block++ {
		digest = sha512.Sum512(append(pair[:len(pair):len(pair)], block))
		out = append(out, digest[:]...)
	}

	return out[:chunk]
}

// Pairs returns the function that hashes consecutive pairs of chunks of the
// given size from input into dst, one chunk per pair, as a hasher.HashFn
// does. It is safe for concurrent use and supports a dst that overlaps the
// front of input.
func Pairs(chunk int) func(dst, input []byte) error {
	return func(dst, input []byte) error {
		for i := 0; i+2*chunk <= len(input); i += 2 * chunk {
			copy(dst[i/2:i/2+chunk], Sum(input[i:i+2*chunk]))
		}

		return nil
	}
}
