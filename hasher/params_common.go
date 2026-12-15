// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0

package hasher

const (
	// asyncBufSize is the size of every job input buffer. Jobs are capped
	// at lazyFlushChunks, so all buffers are interchangeable and no other
	// size ever needs allocating: wider regions reduce as a sequence of
	// cap-sized jobs whose remainder carries over to the next round.
	asyncBufSize = lazyFlushChunks * 32
	// asyncSpareSize is the capacity job buffers are made with. A run
	// handed to a job leaves with the array it was written in, and a job
	// buffer becomes the hasher's (see enqueue): beyond the run itself it
	// has room for an eighth of a run in front of the next one, which is
	// the roots and holes a walk has there. A run with more in front of it
	// is copied.
	asyncSpareSize = asyncBufSize + asyncBufSize/8

	// backing array; larger rings (workers > 8) allocate once.
)
