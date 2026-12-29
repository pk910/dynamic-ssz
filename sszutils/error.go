// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package sszutils

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// Sentinel errors for SSZ operations. Downstream consumers can check error
// categories via errors.Is(err, sszutils.ErrOffset) etc.
var (
	// ErrUnexpectedEOF is returned when the SSZ input is shorter than the
	// type requires (e.g. not enough bytes to decode a uint64).
	ErrUnexpectedEOF = fmt.Errorf("unexpected end of SSZ")

	// ErrNegativeRead is returned when an io.Reader violates the io.Reader
	// contract by reporting a negative byte count, or more bytes than the
	// buffer it was given.
	ErrNegativeRead = fmt.Errorf("reader returned an invalid byte count")

	// ErrOffset is returned when an SSZ offset is out of range, does not
	// monotonically increase, or a field does not consume exactly the
	// byte range its offset pair implied.
	ErrOffset = fmt.Errorf("incorrect offset")

	// ErrInvalidValueRange is returned when an SSZ value is outside the
	// valid domain for its type (e.g. non-zero padding bits in a
	// bitvector, unterminated bitlist, or invalid union selector).
	ErrInvalidValueRange = fmt.Errorf("invalid value range")

	// ErrVectorLength is returned when a vector or fixed-length byte
	// array has a length that does not match the schema.
	ErrVectorLength = fmt.Errorf("incorrect vector length")

	// ErrListTooBig is returned when a list's length exceeds its declared
	// SSZ maximum.
	ErrListTooBig = fmt.Errorf("list length is higher than max value")

	// ErrNotImplemented is returned when the SSZ codec encounters a Go
	// type or feature it does not support.
	ErrNotImplemented = fmt.Errorf("not implemented")

	// ErrStreamTooLarge is returned when decoding a stream of unknown length
	// would consume more bytes than the decoder's configured maximum. Unknown-
	// length decoding is always bounded; see WithMaxStreamSize.
	ErrStreamTooLarge = fmt.Errorf("ssz stream exceeds maximum size")

	// ErrPayloadTooLarge narrows ErrStreamTooLarge to the case where a
	// caller-supplied read cap was exceeded, as opposed to the decoder's global
	// stream allowance. Both causes are "too large", so this wraps
	// ErrStreamTooLarge and carries its message unchanged; decoders match on it
	// to tell an ssz-max violation apart from a stream-allowance violation
	// instead of attributing every overrun to the schema limit.
	ErrPayloadTooLarge = fmt.Errorf("%w", ErrStreamTooLarge)

	// ErrPlatformOverflow is returned when a SSZ length or count exceeds
	// the platform's integer range (>31-bit sizes on 32-bit platforms).
	ErrPlatformOverflow = fmt.Errorf("value exceeds platform integer range")

	// ErrSszSizeExceeded is returned when a size passes the largest size the
	// 4-byte SSZ offset can express, which no target encodes. A size only this
	// target cannot hold is ErrPlatformOverflow instead.
	ErrSszSizeExceeded = fmt.Errorf("ssz size exceeds the maximum encodable size")

	// ErrChunkLimitExceeded is returned when a walk merkleizes more chunks
	// than the limit it was given holds. Both engines refuse an over-capacity
	// value before it reaches a walker, so the surplus comes from a hash
	// method that left more than one leaf per value.
	ErrChunkLimitExceeded = fmt.Errorf("merkleized more chunks than the limit holds")

	// ErrMaxDepthExceeded is returned when a value nests deeper than the
	// configured maximum. Only recursive types can reach an input-controlled
	// depth; the bound turns what would be an unrecoverable stack overflow into
	// an error the caller can handle. See WithMaxNestingDepth.
	ErrMaxDepthExceeded = fmt.Errorf("maximum nesting depth exceeded")

	// ErrHashAlgorithmMismatch is returned when a call names a hash algorithm
	// other than the one the given hash walker compresses with, when a type
	// that offers only an argument-less HashTreeRoot(), which hashes with
	// SHA256, is hashed by a walker of another hash, and when a node or
	// subtree is added to a tree built for another hash algorithm or chunk
	// size.
	ErrHashAlgorithmMismatch = fmt.Errorf("hash algorithm mismatch")

	// ErrChunkSizeMismatch is returned when a walk hands a hash walker
	// something that holds only for chunks of DefaultChunkSize bytes while the
	// walker hashes chunks of another size: a packed scope that names no value
	// size, a list reduced with a chunk limit that scope does not vouch for,
	// or a request for a 32-byte root.
	ErrChunkSizeMismatch = fmt.Errorf("walk does not fit the chunk size of the hash walker")

	// ErrBitlistNotTerminated is an alias for ErrInvalidValueRange,
	// retained for backward compatibility. New code should use
	// ErrInvalidValueRange with a descriptive message instead.
	ErrBitlistNotTerminated = ErrInvalidValueRange

	// ErrInvalidUnionVariant is an alias for ErrInvalidValueRange,
	// retained for backward compatibility. New code should use
	// ErrInvalidValueRange with a descriptive message instead.
	ErrInvalidUnionVariant = ErrInvalidValueRange
)

// Sentinel errors for type introspection (type cache / descriptor building).
// These are returned during schema analysis of Go types, not at
// marshal/unmarshal time. Check with errors.Is(err, sszutils.ErrUnsupportedType) etc.
var (
	// ErrUnsupportedType is returned when a Go type kind is fundamentally
	// incompatible with SSZ (e.g. maps, channels, functions, interfaces).
	ErrUnsupportedType = fmt.Errorf("unsupported type")

	// ErrTypeMismatch is returned when the SSZ type assigned via tag or
	// auto-detection does not match the Go type's kind (e.g. ssz-type:"uint64"
	// on a bool field).
	ErrTypeMismatch = fmt.Errorf("type mismatch")

	// ErrInvalidTag is returned when a struct tag is malformed or contains
	// an unrecognized value (e.g. ssz-type:"foobar", non-numeric ssz-size).
	ErrInvalidTag = fmt.Errorf("invalid tag")

	// ErrInvalidConstraint is returned when tag values are syntactically
	// valid but semantically wrong (e.g. ssz-size:2 on a bool, bit-size on
	// a non-bitvector, vector size exceeding array length, duplicate ssz-index).
	ErrInvalidConstraint = fmt.Errorf("invalid constraint")

	// ErrExtendedTypeDisabled is returned when an extended SSZ type (signed
	// integers, floats, optionals, big.Int) is used without enabling the
	// ExtendedTypes flag on the TypeCache.
	ErrExtendedTypeDisabled = fmt.Errorf("extended type not enabled")

	// ErrScopeShapeMismatch is returned when a hashing scope is reduced in a
	// different tree shape than it was opened for: opened for the progressive
	// shape and reduced as a binary tree, or the reverse. The two shapes
	// disagree about what the accumulated chunks mean, so the reduction has no
	// defined answer -- for a progressive scope reduced as binary it even
	// depends on the collapse hints received, which are optional by contract.
	// A scope that declares no shape, opened with Index or with
	// TreeTypeNone, may be reduced either way: that is how generated code
	// before StartTree spells a progressive container.
	ErrScopeShapeMismatch = fmt.Errorf("scope reduced in a shape it was not opened for")

	// ErrMissingInterface is returned when a required method or interface
	// is not found on a type (e.g. missing GetDescriptorType method,
	// custom type without fastssz marshaler/hasher).
	ErrMissingInterface = fmt.Errorf("missing interface")
)

// sszError is an internal structured error type for SSZ operations. It wraps a
// base sentinel error (e.g. ErrUnexpectedEOF) with a detail message and a
// field path that is built up as the error bubbles through the call stack.
//
// Downstream consumers can use errors.Is(err, sszutils.ErrUnexpectedEOF) to
// check the error category; the Path and Message methods, reached through
// errors.As, expose the details.
type sszError struct {
	// err is the underlying sentinel error (e.g. ErrUnexpectedEOF, ErrOffset).
	err error

	// message provides additional context about the error.
	message string

	// segment is the field segment this level adds and inner the error it
	// wraps, so an error bubbling through n levels costs n small values
	// rather than n copies of a growing path. depth counts the segments;
	// the outermost level holds the root field, giving Error() its jq-style
	// path like "Block.Body.Attestations[3]" by walking inward.
	segment string
	inner   *sszError
	depth   int
}

// Error builds a human-readable error string with the full field path.
func (e *sszError) Error() string {
	var b strings.Builder

	if e.depth > 0 {
		for level := e; level != nil && level.depth > 0; level = level.inner {
			seg := level.segment
			if level == e || (seg != "" && seg[0] == '[') {
				b.WriteString(seg)
			} else {
				b.WriteByte('.')
				b.WriteString(seg)
			}
		}

		b.WriteString(": ")
	}

	if e.err != nil {
		b.WriteString(e.err.Error())
	}

	if e.message != "" {
		if e.err != nil {
			b.WriteString(": ")
		}
		b.WriteString(e.message)
	}

	return b.String()
}

// Unwrap returns the base sentinel error, enabling errors.Is() checks.
func (e *sszError) Unwrap() error {
	return e.err
}

// Path returns the field path of the sszError, innermost segment first.
func (e *sszError) Path() []string {
	if e.depth == 0 {
		return nil
	}
	path := make([]string, e.depth)
	i := e.depth - 1
	for level := e; level != nil && level.depth > 0; level = level.inner {
		path[i] = level.segment
		i--
	}
	return path
}

// Message returns the detail message of the sszError.
func (e *sszError) Message() string {
	return e.message
}

// NewSszError creates a new sszError with the given sentinel and detail message.
func NewSszError(base error, msg string) error {
	return &sszError{err: base, message: msg}
}

// NewSszErrorf creates a new sszError with a formatted detail message.
func NewSszErrorf(base error, format string, args ...any) error {
	return &sszError{err: base, message: fmt.Sprintf(format, args...)}
}

// ErrorWithPath appends a path segment to an sszError as it bubbles up.
// If err is not already an sszError, it is wrapped in one. The input error
// is never mutated: the new level points at it.
func ErrorWithPath(err error, segment string) error {
	var se *sszError
	if errors.As(err, &se) {
		return &sszError{err: se.err, message: se.message, segment: segment, inner: se, depth: se.depth + 1}
	}

	return &sszError{err: err, segment: segment, depth: 1}
}

// ErrorWithPathf appends a formatted path segment to an sszError as it bubbles up.
// If err is not already an sszError, it is wrapped in one.
// Segments are collected innermost-first and reversed when formatting.
func ErrorWithPathf(err error, format string, args ...any) error {
	return ErrorWithPath(err, fmt.Sprintf(format, args...))
}

// ---------------------------------------------------------------------------
// Error constructor functions
//
// Each function creates a fresh sszError wrapping the appropriate sentinel.
// Using dedicated constructors instead of inline NewSszError/NewSszErrorf
// keeps error messages consistent across codegen and reflection, and
// reduces boilerplate in generated code.
// ---------------------------------------------------------------------------

// --- ErrUnexpectedEOF constructors ---

// ErrFixedFieldsEOFFn is returned when the buffer is too short for
// the fixed-size portion of a container.
func ErrFixedFieldsEOFFn(have, needed any) error {
	return &sszError{
		err:     ErrUnexpectedEOF,
		message: fmt.Sprintf("not enough data for fixed fields (have %v, needed %v)", have, needed),
	}
}

// ErrNeedBytesFn is returned when a primitive type cannot be decoded
// because the buffer is too short (e.g. "need 4 bytes for uint32").
func ErrNeedBytesFn(needed int, typeName string) error {
	if needed == 1 {
		return &sszError{
			err:     ErrUnexpectedEOF,
			message: fmt.Sprintf("need 1 byte for %s", typeName),
		}
	}
	return &sszError{
		err:     ErrUnexpectedEOF,
		message: fmt.Sprintf("need %d bytes for %s", needed, typeName),
	}
}

// ErrByteVectorEOFFn is returned when the buffer is too short for a
// byte vector / byte array.
func ErrByteVectorEOFFn(have, needed any) error {
	return &sszError{
		err:     ErrUnexpectedEOF,
		message: fmt.Sprintf("not enough data for byte vector (have %v, needed %v)", have, needed),
	}
}

// ErrVectorElementsEOFFn is returned when the buffer is too short for
// static vector elements.
func ErrVectorElementsEOFFn(have, needed any) error {
	return &sszError{
		err:     ErrUnexpectedEOF,
		message: fmt.Sprintf("not enough data for vector elements (have %v, needed %v)", have, needed),
	}
}

// ErrVectorOffsetsEOFFn is returned when the buffer is too short for
// the vector offset table.
func ErrVectorOffsetsEOFFn(have, needed any) error {
	return &sszError{
		err:     ErrUnexpectedEOF,
		message: fmt.Sprintf("not enough data for vector offsets (have %v, needed %v)", have, needed),
	}
}

// ErrListOffsetsEOFFn is returned when the buffer is too short for the
// list offset table.
func ErrListOffsetsEOFFn(have, needed any) error {
	return &sszError{
		err:     ErrUnexpectedEOF,
		message: fmt.Sprintf("not enough data for list offsets (have %v, needed %v)", have, needed),
	}
}

// ErrListNotAlignedFn is returned when a list's byte length is not an
// exact multiple of the element size.
func ErrListNotAlignedFn(length, elemSize any) error {
	return &sszError{
		err:     ErrInvalidValueRange,
		message: fmt.Sprintf("list length %v is not a multiple of element size %v", length, elemSize),
	}
}

// ErrListRegionTooSmallFn is returned when a dynamic list's offset table
// declares more elements than the region can physically hold. The table costs
// four bytes per element and each body costs at least the element's fixed
// section, so a count above (regionBytes - tableBytes) / minElemSize describes
// bodies that cannot exist. Rejecting it here keeps a compact offset table from
// sizing an allocation that the element decode would only fail afterwards.
func ErrListRegionTooSmallFn(count, minElemSize, available any) error {
	return &sszError{
		err:     ErrOffset,
		message: fmt.Sprintf("list declares %v elements of at least %v bytes, but only %v bytes remain for them", count, minElemSize, available),
	}
}

// ErrInvalidListStartOffsetFn is returned when the first offset in a
// dynamic list is malformed (not a multiple of 4 or out of range).
func ErrInvalidListStartOffsetFn(offset, bufLen any) error {
	return &sszError{
		err:     ErrOffset,
		message: fmt.Sprintf("invalid list start offset %v (length %v)", offset, bufLen),
	}
}

// ErrUnionSelectorEOFFn is returned when there is no byte available to
// read the union selector.
func ErrUnionSelectorEOFFn() error {
	return &sszError{err: ErrUnexpectedEOF, message: "need 1 byte for union selector"}
}

// ErrUnionVariantEOFFn is returned when the buffer is too short for
// a union variant value.
func ErrUnionVariantEOFFn(have, needed any) error {
	return &sszError{
		err:     ErrUnexpectedEOF,
		message: fmt.Sprintf("not enough data for union variant (have %v, needed %v)", have, needed),
	}
}

// ErrOptionalFlagEOFFn is returned when there is no byte available to
// read the optional presence flag.
func ErrOptionalFlagEOFFn() error {
	return &sszError{err: ErrUnexpectedEOF, message: "need 1 byte for optional presence flag"}
}

// ErrOptionalValueEOFFn is returned when the buffer is too short for
// an optional value.
func ErrOptionalValueEOFFn() error {
	return &sszError{err: ErrUnexpectedEOF, message: "not enough data for optional value"}
}

// --- ErrOffset constructors ---

// ErrFirstOffsetMismatchFn is returned when the first dynamic field's
// offset does not equal the expected static-part length.
func ErrFirstOffsetMismatchFn(offset, expected any) error {
	return &sszError{
		err:     ErrOffset,
		message: fmt.Sprintf("first offset %v does not match expected %v", offset, expected),
	}
}

// ErrOffsetOutOfRangeFn is returned when a field offset is not
// monotonically increasing or exceeds the data bounds.
func ErrOffsetOutOfRangeFn(offset, prev, limit any) error {
	return &sszError{
		err:     ErrOffset,
		message: fmt.Sprintf("offset %v out of range (prev %v, max %v)", offset, prev, limit),
	}
}

// ErrFieldNotConsumedFn is returned when a static-size field did not
// advance the decoder position by exactly the expected amount.
func ErrFieldNotConsumedFn(pos, expected any) error {
	return &sszError{
		err:     ErrOffset,
		message: fmt.Sprintf("field consumed to position %v, expected %v", pos, expected),
	}
}

// ErrBitlistBytesFn is returned when a bitlist's encoded byte region already
// exceeds the byte capacity of its declared bit limit, before the terminator
// (and thus the exact bit count) has been read.
func ErrBitlistBytesFn(regionBytes, capacityBytes, limit any) error {
	return &sszError{
		err:     ErrListTooBig,
		message: fmt.Sprintf("bitlist occupies %v bytes, exceeding the %v-byte capacity of limit %v", regionBytes, capacityBytes, limit),
	}
}

// ErrTrailingDataFn is returned when a dynamic field or element has
// unconsumed bytes after decoding.
func ErrTrailingDataFn(trailing any) error {
	return &sszError{
		err:     ErrOffset,
		message: fmt.Sprintf("%v bytes trailing data", trailing),
	}
}

// ErrElementOffsetOutOfRangeFn is returned when a dynamic collection
// element's offset is out of the valid data range.
func ErrElementOffsetOutOfRangeFn(end, start, limit any) error {
	return &sszError{
		err:     ErrOffset,
		message: fmt.Sprintf("element offset %v out of range (start %v, max %v)", end, start, limit),
	}
}

// ErrStaticElementNotConsumedFn is returned when a static collection
// element did not advance the decoder position by exactly the expected
// amount.
func ErrStaticElementNotConsumedFn(pos, expected any) error {
	return &sszError{
		err:     ErrOffset,
		message: fmt.Sprintf("element consumed to position %v, expected %v", pos, expected),
	}
}

// --- ErrVectorLength constructors ---

// ErrVectorLengthFn is returned when a vector or fixed-size byte array
// has more elements than the schema allows.
func ErrVectorLengthFn(length, limit any) error {
	return &sszError{
		err:     ErrVectorLength,
		message: fmt.Sprintf("vector length %v exceeds limit %v", length, limit),
	}
}

// ErrVectorSizeExceedsArrayFn is returned when a dynamic size expression
// yields a vector size larger than the backing Go array. That is a mismatch
// between the spec values and the Go type rather than anything about the value
// being encoded, which is why it carries ErrInvalidConstraint -- the same
// sentinel the reflection engine raises when it catches the mismatch while
// building the descriptor.
func ErrVectorSizeExceedsArrayFn(dynamicSize, arrayLen any) error {
	return &sszError{
		err:     ErrInvalidConstraint,
		message: fmt.Sprintf("dynamic vector size %v exceeds array length %v", dynamicSize, arrayLen),
	}
}

// ErrOffsetOverflowFn is returned when a computed offset exceeds the 4-byte
// SSZ offset range, i.e. the encoded object grew past 2^32-1 bytes.
func ErrOffsetOverflowFn(offset any) error {
	return &sszError{
		err:     ErrOffset,
		message: fmt.Sprintf("offset %v exceeds the 4-byte SSZ offset range", offset),
	}
}

// SizeLimitSentinel is the condition a size this target cannot use belongs to.
// A size past the 4-byte SSZ offset is ErrSszSizeExceeded: no target encodes
// it. A narrower one has only run out of int, which a target with a wider one
// would not have, so it is ErrPlatformOverflow.
func SizeLimitSentinel(size uint64) error {
	if size > math.MaxUint32 {
		return ErrSszSizeExceeded
	}
	return ErrPlatformOverflow
}

// --- ErrInvalidValueRange constructors ---

// ErrBitvectorPaddingFn is returned when a bitvector's padding bits
// (above the declared bit-size) are non-zero.
func ErrBitvectorPaddingFn() error {
	return &sszError{
		err:     ErrInvalidValueRange,
		message: "bitvector padding bits are not zero",
	}
}

// ErrBitlistNotTerminatedFn is returned when a bitlist is missing its
// mandatory termination bit.
func ErrBitlistNotTerminatedFn() error {
	return &sszError{
		err:     ErrInvalidValueRange,
		message: "bitlist missing termination bit",
	}
}

// ErrInvalidBoolValueFn is returned when a bool byte is neither 0 nor 1.
func ErrInvalidBoolValueFn() error {
	return &sszError{
		err:     ErrInvalidValueRange,
		message: "bool value must be 0 or 1",
	}
}

// ErrInvalidUnionVariantFn is returned when a union selector byte does
// not match any declared variant.
func ErrInvalidUnionVariantFn() error {
	return &sszError{
		err:     ErrInvalidValueRange,
		message: "invalid union variant selector",
	}
}

// ErrUnionTypeMismatchFn is returned when the concrete type stored in
// a union's Data field does not match the expected variant type.
func ErrUnionTypeMismatchFn() error {
	return &sszError{
		err:     ErrInvalidValueRange,
		message: "union variant type mismatch",
	}
}

// ErrTimeTypeExpectedFn is returned when a uint64-backed time field
// does not hold a time.Time value.
func ErrTimeTypeExpectedFn(got any) error {
	return &sszError{
		err:     ErrInvalidValueRange,
		message: fmt.Sprintf("time.Time type expected, got %v", got),
	}
}

// ErrBigIntTypeExpectedFn is returned when a BigInt SSZ field does not
// hold a big.Int value.
func ErrBigIntTypeExpectedFn(got any) error {
	return &sszError{
		err:     ErrInvalidValueRange,
		message: fmt.Sprintf("big.Int type expected, got %v", got),
	}
}

// ErrLargeUintLengthFn is returned when a uint128/uint256 backing
// array has an unexpected byte length.
func ErrLargeUintLengthFn(got, expected any) error {
	return &sszError{
		err:     ErrInvalidValueRange,
		message: fmt.Sprintf("large uint type does not have expected data length (%v != %v)", got, expected),
	}
}

// ErrSszSizeLimitFn is returned when a declared count of elemWidth-byte units
// states a size past the SSZ size limit. The size is value*elemWidth, weighed
// by dividing the limit instead of forming it, so a product wide enough to
// pass the limit cannot wrap before it names the condition it belongs to.
func ErrSszSizeLimitFn(description string, value, elemWidth uint64) error {
	if elemWidth == 0 {
		// A value with no width states itself.
		elemWidth = 1
	}
	err := ErrPlatformOverflow
	if value > math.MaxUint32/elemWidth {
		err = ErrSszSizeExceeded
	}
	return &sszError{
		err:     err,
		message: fmt.Sprintf("%s %d exceeds the SSZ size limit of %d", description, value, uint64(MaxSszSize)/elemWidth),
	}
}

// ErrChunkLimitFn names the chunk count a walk reduced and the limit it was
// given for it.
func ErrChunkLimitFn(count, limit any) error {
	return &sszError{
		err:     ErrChunkLimitExceeded,
		message: fmt.Sprintf("%v chunks merkleized against a limit of %v", count, limit),
	}
}

// --- ErrListTooBig constructors ---

// ErrListLengthFn is returned when a list's element count exceeds the
// declared maximum.
func ErrListLengthFn(length, limit any) error {
	return &sszError{
		err:     ErrListTooBig,
		message: fmt.Sprintf("list length %v exceeds maximum %v", length, limit),
	}
}

// ErrBitlistLengthFn is returned when a bitlist's bit count exceeds
// the declared maximum.
func ErrBitlistLengthFn(length, limit any) error {
	return &sszError{
		err:     ErrListTooBig,
		message: fmt.Sprintf("bitlist length %v exceeds maximum %v", length, limit),
	}
}

// --- ErrNotImplemented constructors ---

// ErrUnknownTypeFn is returned when the type dispatcher encounters a
// type it does not handle.
func ErrUnknownTypeFn(typeName any) error {
	return &sszError{
		err:     ErrNotImplemented,
		message: fmt.Sprintf("unknown type: %v", typeName),
	}
}

// ErrCustomTypeNotSupportedFn is the error of generated code that reaches a
// custom type with no method for the operation. The generator refuses to
// generate such code; the function serves generated code that carries the
// call.
func ErrCustomTypeNotSupportedFn() error {
	return &sszError{err: ErrNotImplemented, message: "custom type not supported"}
}

// --- ErrStreamTooLarge constructors ---

// ErrPayloadTooLargeFn is returned when a region consumed to its end (or to
// EOF) is larger than the caller-supplied maximum.
func ErrPayloadTooLargeFn(length, maxLen any) error {
	return &sszError{
		err:     ErrPayloadTooLarge,
		message: fmt.Sprintf("payload length %v exceeds maximum %v", length, maxLen),
	}
}

// ErrStreamTooLargeFn is returned when a stream of unknown length exceeds the
// decoder's configured maximum stream size.
func ErrStreamTooLargeFn(maxSize any) error {
	return &sszError{
		err:     ErrStreamTooLarge,
		message: fmt.Sprintf("unknown-length ssz stream exceeds maximum size %v", maxSize),
	}
}

// --- ErrMaxDepthExceeded constructors ---

// ErrMaxDepthExceededFn is returned when a value nests deeper than the
// configured maximum.
func ErrMaxDepthExceededFn(maxDepth any) error {
	return &sszError{
		err:     ErrMaxDepthExceeded,
		message: fmt.Sprintf("value nests deeper than the maximum of %v", maxDepth),
	}
}

// --- ErrPlatformOverflow constructors ---

// ErrPlatformOverflowFn is returned when a SSZ size or count exceeds the
// platform's integer range (e.g. >31 bits on 32-bit systems). A value past the
// SSZ size limit is past every target's reach, not only this one's, so it is
// reported as the size limit instead. A value of no integer type states no
// width to weigh, so it is reported against the platform's range.
func ErrPlatformOverflowFn(description string, value any) error {
	if width, ok := unsignedWidth(value); ok {
		return ErrPlatformOverflowWidthFn(description, width)
	}

	return &sszError{
		err:     ErrPlatformOverflow,
		message: fmt.Sprintf("%s %v exceeds platform int max", description, value),
	}
}

// ErrPlatformOverflowWidthFn is ErrPlatformOverflowFn for a width already held
// as a number. Handing one to an any parameter puts it on the heap, and the
// sites that report this are reached from the walks, so they state the width
// as a width.
func ErrPlatformOverflowWidthFn(description string, width uint64) error {
	if width > math.MaxUint32 {
		return &sszError{
			err:     ErrSszSizeExceeded,
			message: fmt.Sprintf("%s %d exceeds the SSZ size limit", description, width),
		}
	}

	return &sszError{
		err:     ErrPlatformOverflow,
		message: fmt.Sprintf("%s %d exceeds platform int max", description, width),
	}
}

// unsignedWidth reads the width a value states, for the integer types a size or
// a count is carried in. A negative one states no width past any limit.
func unsignedWidth(value any) (uint64, bool) {
	switch n := value.(type) {
	case uint:
		return uint64(n), true
	case uint8:
		return uint64(n), true
	case uint16:
		return uint64(n), true
	case uint32:
		return uint64(n), true
	case uint64:
		return n, true
	case int:
		return uint64(max(n, 0)), true
	case int8:
		return uint64(max(n, 0)), true
	case int16:
		return uint64(max(n, 0)), true
	case int32:
		return uint64(max(n, 0)), true
	case int64:
		return uint64(max(n, 0)), true
	}

	return 0, false
}
