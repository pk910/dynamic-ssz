// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

// Package zerohash gives the packages of this module what a hash algorithm
// hashes a tree with in place, where the public API hands out copies.
package zerohash

// Hashing returns the function, the zero subtree roots and the chunk size of
// a *hasher.Algorithm. The roots are one chunk per tree depth, in one slice
// that every hasher of that hash reads: it must not be written. An Algorithm
// whose hash could not be identified has no roots: its function is asked
// again, and what it reports is returned while it fails. The hasher package
// installs Hashing when it is initialized.
var Hashing func(algorithm any) (fn func(dst, input []byte) error, zero []byte, chunk int, err error)
