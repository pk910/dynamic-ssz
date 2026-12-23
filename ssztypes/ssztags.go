// Copyright (c) 2025 pk910
// SPDX-License-Identifier: Apache-2.0
// This file is part of the dynamic-ssz library.

package ssztypes

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/pk910/dynamic-ssz/sszutils"
)

// SszType identifies the SSZ encoding type for a field or value.
// It covers basic types (bool, uintN), complex types (container, list, vector,
// bitlist, bitvector), progressive types, unions, and extended non-standard
// types (signed integers, floats, bigint).
type SszType uint8

const (
	SszUnspecifiedType SszType = iota
	SszCustomType
	SszTypeWrapperType

	// basic types
	SszBoolType
	SszUint8Type
	SszUint16Type
	SszUint32Type
	SszUint64Type
	SszUint128Type
	SszUint256Type

	// complex types
	SszContainerType
	SszListType
	SszVectorType
	SszBitlistType
	SszBitvectorType
	SszUnionType
	SszProgressiveListType
	SszProgressiveBitlistType
	SszProgressiveContainerType
	SszCompatibleUnionType

	// extended types (not supported by SSZ spec)
	SszInt8Type
	SszInt16Type
	SszInt32Type
	SszInt64Type
	SszBigIntType
	SszFloat32Type
	SszFloat64Type
	SszOptionalType

	// canonical SSZ encodings expressed via Go conveniences
	SszOptionalListType // pointer encoded as canonical List[T, 1]
)

// IsBasic reports whether t is a basic type: a boolean or a fixed-width number.
// Basic values are packed into 32-byte chunks when a list or vector of them is
// merkleized.
func (t SszType) IsBasic() bool {
	switch t {
	case SszBoolType, SszUint8Type, SszUint16Type, SszUint32Type, SszUint64Type, SszUint128Type, SszUint256Type,
		SszInt8Type, SszInt16Type, SszInt32Type, SszInt64Type, SszFloat32Type, SszFloat64Type:
		return true
	default:
		return false
	}
}

// Tag names for the two unbounded-by-tag types, shared with the messages that
// name them back to the user.
const (
	sszTypeNameList    = "list"
	sszTypeNameBitlist = "bitlist"
)

// SszTypeHint holds a parsed SSZ type hint from an ssz-type struct tag.
// Multiple hints may be present for nested types (e.g., a list of vectors).
type SszTypeHint struct {
	Type SszType
}

// resolveTypeHints reads the type hints a tag states. The plain fastssz `ssz`
// tag stands in for `ssz-type` where no `ssz-type` is given, so the reflection
// engine agrees with fastssz delegation and generated code instead of silently
// ignoring it (e.g. `ssz:"bitlist"`).
//
// A tag can carry both, since a field's own tag is joined with its type's
// annotation and either may state the type. They are compared as the types
// they name rather than as text, so synonyms agree: stating the same type
// twice is the type, and stating two is a field with no single answer.
func resolveTypeHints(structTag reflect.StructTag) ([]SszTypeHint, error) {
	sszTypeStr, hasSszType := structTag.Lookup("ssz-type")
	sszStr, hasSsz := structTag.Lookup("ssz")

	switch {
	case !hasSszType && !hasSsz:
		return nil, nil
	case !hasSsz:
		return parseTypeHintList(sszTypeStr)
	case !hasSszType:
		return parseTypeHintList(sszStr)
	}

	typeHints, err := parseTypeHintList(sszTypeStr)
	if err != nil {
		return nil, err
	}
	sszHints, err := parseTypeHintList(sszStr)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(typeHints, sszHints) {
		return nil, sszutils.NewSszErrorf(sszutils.ErrInvalidTag,
			"'ssz' and 'ssz-type' tags name different types (%q and %q); use only one", sszStr, sszTypeStr)
	}

	return typeHints, nil
}

// parseTypeHintList reads the comma-separated type names of one tag value,
// one hint per nesting level.
func parseTypeHintList(value string) ([]SszTypeHint, error) {
	parts := strings.Split(value, ",")
	hints := make([]SszTypeHint, 0, len(parts))
	for _, typeStr := range parts {
		sszType, err := ParseSszType(strings.TrimSpace(typeStr))
		if err != nil {
			return nil, err
		}
		hints = append(hints, SszTypeHint{Type: sszType})
	}

	return hints, nil
}

// ParseSszType converts an ssz-type tag string value (e.g., "container",
// "list", "uint64") into the corresponding SszType constant. Returns an
// error for unrecognized type strings.
func ParseSszType(typeStr string) (SszType, error) {
	switch typeStr {
	case "?", "auto":
		return SszUnspecifiedType, nil
	case "custom":
		return SszCustomType, nil
	case "wrapper", "type-wrapper":
		return SszTypeWrapperType, nil

	// basic types
	case "bool":
		return SszBoolType, nil
	case "uint8":
		return SszUint8Type, nil
	case "uint16":
		return SszUint16Type, nil
	case "uint32":
		return SszUint32Type, nil
	case "uint64":
		return SszUint64Type, nil
	case "uint128":
		return SszUint128Type, nil
	case "uint256":
		return SszUint256Type, nil

	// complex types
	case "container":
		return SszContainerType, nil
	case sszTypeNameList:
		return SszListType, nil
	case "vector":
		return SszVectorType, nil
	case sszTypeNameBitlist:
		return SszBitlistType, nil
	case "bitvector":
		return SszBitvectorType, nil
	case "progressive-list":
		return SszProgressiveListType, nil
	case "progressive-bitlist":
		return SszProgressiveBitlistType, nil
	case "progressive-container":
		return SszProgressiveContainerType, nil
	case "compatible-union":
		return SszCompatibleUnionType, nil
	case "union":
		return SszUnionType, nil

	// extended types (not supported by SSZ spec)
	case "int8":
		return SszInt8Type, nil
	case "int16":
		return SszInt16Type, nil
	case "int32":
		return SszInt32Type, nil
	case "int64":
		return SszInt64Type, nil
	case "bigint":
		return SszBigIntType, nil
	case "float32":
		return SszFloat32Type, nil
	case "float64":
		return SszFloat64Type, nil
	case "optional":
		return SszOptionalType, nil

	// canonical SSZ encodings expressed via Go conveniences
	case "optional-list":
		return SszOptionalListType, nil

	default:
		return SszUnspecifiedType, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "invalid ssz-type tag '%v'", typeStr)
	}
}

// IsSszExcluded reports whether a struct field is excluded from SSZ processing
// via `ssz-type:"-"`. Such a field is omitted from the SSZ layout entirely (not
// encoded, decoded, sized or hashed) while remaining an ordinary Go field, so
// its type need not be SSZ-compatible.
func IsSszExcluded(tag reflect.StructTag) bool {
	if v, ok := tag.Lookup("ssz-type"); ok {
		return strings.TrimSpace(v) == "-"
	}
	// Honor the fastssz `ssz:"-"` exclude tag when no ssz-type is given.
	if v, ok := tag.Lookup("ssz"); ok {
		return strings.TrimSpace(v) == "-"
	}
	return false
}

func getSszTypeTag(field *reflect.StructField) ([]SszTypeHint, error) {
	hints, err := resolveTypeHints(field.Tag)
	if err != nil {
		return nil, sszutils.ErrorWithPath(err, field.Name)
	}

	return hints, nil
}

// SszSizeHint encapsulates size information for SSZ encoding and decoding, derived from 'ssz-size' and 'dynssz-size' tag annotations.
// It provides detailed insights into the size attributes of fields or types, particularly noting whether sizes are fixed or dynamic,
// and if special specification values are applied, differing from default assumptions.
//
// Fields:
//   - size: A uint64 value indicating the statically annotated size of the type or field, as specified by 'ssz-size' tag annotations.
//     For dynamic fields, where the size may vary depending on the instance of the data, this field is set to 0, and the dynamic flag
//     is used to indicate its dynamic nature.
//   - dynamic: A boolean flag indicating whether the field's size is dynamic, set to true for fields whose size can change or is not fixed
//     at compile time. This determination is based on the presence of 'dynssz-size' annotations or the inherent variability of the type.
//   - custom: A boolean indicating whether a non-default specification value has been applied to the type or field, typically through
//     'dynssz-size' annotations, suggesting a deviation from standard size expectations that might influence the encoding or decoding process.
//   - bits: A boolean flag indicating whether the size is in bits rather than bytes.
//   - expr: The dynamic expression used to calculate the size of the field, typically through 'dynssz-size' annotations.
//

type SszSizeHint struct {
	Size    int64
	Dynamic bool
	Custom  bool
	Bits    bool
	Expr    string
}

// exceedsSizeLimit reports whether a declared length passes the SSZ size
// limit. A bit count is measured by the bytes it occupies, so the limit stays
// in the byte domain wherever it is applied: a count occupies more than the
// limit exactly when it passes eight times the limit, which states the rule
// without forming the division.
func exceedsSizeLimit(value uint64, bits bool) bool {
	if bits {
		return value > uint64(sszutils.MaxSszSize)*8
	}
	return value > sszutils.MaxSszSize
}

// getSszSizeTag parses the 'ssz-size'/'ssz-bitsize' and 'dynssz-size'/'dynssz-bitsize' tag annotations from a struct field and returns
// size hints based on these annotations. This function is integral for understanding the expected size constraints of fields,
// particularly when dealing with slices or arrays that may have fixed or dynamic lengths specified through these tags.
//
// Parameters:
//   - ds: The dynamic specs to use for resolving spec values.
//   - field: A pointer to the reflect.StructField being examined. The field's tags are inspected to extract 'ssz-size'/'ssz-bitsize'
//     and 'dynssz-size'/'dynssz-bitsize' annotations, which provide crucial size information for encoding or decoding processes.
//
// Returns:
//   - A slice of SszSizeHint, which are derived from the parsed tag annotations. These hints inform the marshalling
//     and unmarshalling functions about the size characteristics of the field, enabling accurate handling of both
//     static and dynamic sized elements within struct fields.
//   - An error if the tag parsing encounters issues, such as malformed annotations or unsupported specifications within
//     the tags. This ensures that size calculations and subsequent encoding or decoding actions can rely on valid and
//     correctly interpreted size information.
func getSszSizeTag(ds sszutils.DynamicSpecs, field *reflect.StructField) ([]SszSizeHint, error) {
	sszSizes := []SszSizeHint{}

	// parse `ssz-size` first, these are the default values used by fastssz
	var sszSizeParts, sszBitsizeParts []string

	sszSizeLen := 0

	if fieldSszSizeStr, fieldHasSszSize := field.Tag.Lookup("ssz-size"); fieldHasSszSize {
		sszSizeParts = strings.Split(fieldSszSizeStr, ",")
		sszSizeLen = len(sszSizeParts)
	}

	if fieldSszBitsizeStr, fieldHasSszBitsize := field.Tag.Lookup("ssz-bitsize"); fieldHasSszBitsize {
		sszBitsizeParts = strings.Split(fieldSszBitsizeStr, ",")
		if len(sszBitsizeParts) > sszSizeLen {
			sszSizeLen = len(sszBitsizeParts)
		}
	}

	if sszSizeLen > 0 {
		for i := 0; i < sszSizeLen; i++ {
			sszSizeStr := getTagPart(sszSizeParts, i)
			sszBitsizeStr := getTagPart(sszBitsizeParts, i)

			sszSize := SszSizeHint{}

			switch {
			case sszBitsizeStr != "?":
				sszSizeInt, err := strconv.ParseUint(sszBitsizeStr, 10, 63)
				if err != nil {
					return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "error parsing ssz-bitsize tag for '%v' field: %v", field.Name, err)
				}
				if exceedsSizeLimit(sszSizeInt, true) {
					return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "ssz-bitsize tag for '%v' field: %d bits exceed the SSZ size limit", field.Name, sszSizeInt)
				}
				sszSize.Size = int64(sszSizeInt)
				sszSize.Bits = true
			case sszSizeStr != "?":
				sszSizeInt, err := strconv.ParseUint(sszSizeStr, 10, 63)
				if err != nil {
					return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "error parsing ssz-size tag for '%v' field: %v", field.Name, err)
				}
				if sszSizeInt > sszutils.MaxSszSize {
					return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "ssz-size tag for '%v' field: %d exceeds the SSZ size limit", field.Name, sszSizeInt)
				}
				sszSize.Size = int64(sszSizeInt)
			default:
				sszSize.Dynamic = true
			}

			sszSizes = append(sszSizes, sszSize)
		}
	}

	// parse `dynssz-size`/`dynssz-bitsize` next, these are the dynamic values used by dynamic-ssz
	sszSizeParts, sszBitsizeParts = nil, nil
	sszSizeLen = 0

	if fieldSszSizeStr, fieldHasSszSize := field.Tag.Lookup("dynssz-size"); fieldHasSszSize {
		sszSizeParts = strings.Split(fieldSszSizeStr, ",")
		sszSizeLen = len(sszSizeParts)
	}

	if fieldSszBitsizeStr, fieldHasSszBitsize := field.Tag.Lookup("dynssz-bitsize"); fieldHasSszBitsize {
		sszBitsizeParts = strings.Split(fieldSszBitsizeStr, ",")
		if len(sszBitsizeParts) > sszSizeLen {
			sszSizeLen = len(sszBitsizeParts)
		}
	}

	if sszSizeLen > 0 {
		for i := 0; i < sszSizeLen; i++ {
			sszSizeStr := getTagPart(sszSizeParts, i)
			sszBitsizeStr := getTagPart(sszBitsizeParts, i)

			sszSize := SszSizeHint{}
			isExpr := false
			sizeExpr := "?"

			if sszBitsizeStr != "?" {
				sizeExpr = sszBitsizeStr
				sszSize.Bits = true
			} else if sszSizeStr != "?" {
				sizeExpr = sszSizeStr
			}

			// `?` is a placeholder: it declares the dimension dynamic rather
			// than giving it a length. A dimension is either sized or dynamic,
			// so the static and dynamic tags have to agree on which -- one
			// saying `?` while the other names a length describes two different
			// types (list vs vector), and the engines would encode it two ways.
			if i < len(sszSizes) && sszSizes[i].Dynamic != (sizeExpr == "?") {
				return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "conflicting size tags for field %q dimension %d: %s", field.Name, i, placeholderMismatch("ssz-size", "dynssz-size", sszSizes[i].Dynamic))
			}

			// A dimension has one unit. The static tag is the fallback for the
			// dynamic one, so both must be spelled in bits or both in bytes,
			// whether or not the dynamic value resolves.
			if i < len(sszSizes) && sizeExpr != "?" && sszSizes[i].Bits != sszSize.Bits {
				return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "conflicting size units for field %q dimension %d: the static and dynamic size tags use different units (bits vs bytes)", field.Name, i)
			}

			if sizeExpr == "?" {
				sszSize.Dynamic = true
			} else if sszSizeInt, err := strconv.ParseUint(sizeExpr, 10, 63); err == nil {
				if exceedsSizeLimit(sszSizeInt, sszSize.Bits) {
					return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "dynssz-size tag for '%v' field: %d exceeds the SSZ size limit", field.Name, sszSizeInt)
				}
				sszSize.Size = int64(sszSizeInt)
				// A literal only repeats the static length to fill a dimension.
				// One that differs would be served with either value depending on
				// the path taken, so the tag pair has to agree.
				if i < len(sszSizes) && sszSizes[i].Size != sszSize.Size {
					return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "conflicting size tags for field %q dimension %d: dynssz-size literal %d does not repeat ssz-size %d", field.Name, i, sszSize.Size, sszSizes[i].Size)
				}
			} else {
				ok, specVal, err := ds.ResolveSpecValue(sizeExpr)
				if err != nil {
					return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "error parsing dynssz-size tag for '%v' field (%v): %v", field.Name, sizeExpr, err)
				}

				isExpr = true
				if ok {
					// dynamic value from spec
					if specVal > math.MaxInt64 || exceedsSizeLimit(specVal, sszSize.Bits) {
						return sszSizes, sszutils.NewSszErrorf(sszutils.SizeLimitSentinel(specVal), "dynssz-size value for field %q resolves to %d, past the SSZ size limit", field.Name, specVal)
					}
					if specVal == 0 {
						// A dynssz-size that resolves to 0 would form a zero-length
						// vector, which the SSZ spec forbids. Fall back to a positive
						// static ssz-size if one was given; otherwise there is no
						// valid length for this dimension.
						if i < len(sszSizes) && sszSizes[i].Size > 0 {
							continue
						}
						return sszSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "dynssz-size for field %q resolved to 0 with no positive static fallback", field.Name)
					}
					sszSize.Size = int64(specVal)
					// The static tag is what a fastssz method baked in, so the
					// value only makes the dimension dynamic when it differs from
					// that fallback, or when there is no fallback to agree with.
					sszSize.Custom = i >= len(sszSizes) || sszSizes[i].Size != sszSize.Size
				} else {
					// Unknown spec value: keep the fastssz default for this dimension,
					// but keep resolving the remaining dimensions independently
					// (matching the dynssz-max loop and codegen). The static fallback
					// and the expression share one hint.
					//
					// The hint stays non-dynamic: `?` is what declares a dimension
					// dynamic, and a value nobody supplied is a missing length rather
					// than a different SSZ type.
					if i < len(sszSizes) {
						sszSizes[i].Expr = sizeExpr
					} else {
						sszSize.Expr = sizeExpr
						sszSizes = append(sszSizes, sszSize)
					}
					continue
				}
			}

			if i >= len(sszSizes) {
				sszSizes = append(sszSizes, sszSize)
			} else {
				// The dynamic tag overrides the static hint entirely.
				sszSizes[i] = sszSize
			}

			if isExpr {
				sszSizes[i].Expr = sizeExpr
			}
		}
	}

	return sszSizes, nil
}

// SszMaxSizeHint encapsulates max size information for SSZ encoding and decoding, derived from 'ssz-max'/'ssz-bitmax' and 'dynssz-max'/'dynssz-bitmax' tag annotations.
// It provides detailed insights into the max size attributes of fields or types, particularly noting whether max sizes are fixed or dynamic,
// and if special specification values are applied, differing from default assumptions.
//
// Fields:
//   - size: A uint64 value indicating the statically annotated max size of the type or field, as specified by 'ssz-max'/'ssz-bitmax' tag annotations.
//     For dynamic fields, where the max size may vary depending on the instance of the data, this field is set to 0, and the dynamic flag
//     is used to indicate its dynamic nature.
//   - dynamic: A boolean flag indicating whether the field's max size is dynamic, set to true for fields whose max size can change or is not fixed
//     at compile time. This determination is based on the presence of 'dynssz-max'/'dynssz-bitmax' annotations or the inherent variability of the type.
//   - custom: A boolean indicating whether a non-default specification value has been applied to the type or field, typically through
//     'dynssz-max'/'dynssz-bitmax' annotations, suggesting a deviation from standard max size expectations that might influence the encoding or decoding process.
//   - expr: The dynamic expression used to calculate the max size of the field, typically through 'dynssz-max'/'dynssz-bitmax' annotations.
type SszMaxSizeHint struct {
	Size    uint64
	NoValue bool
	Custom  bool
	Expr    string
	Empty   bool // An explicit zero limit from ssz-max:"empty".
}

// parseStaticMaxHint reads one dimension of an ssz-max tag: a number, "?" for
// a dimension that states no limit, or "empty" for a limit of zero.
func parseStaticMaxHint(value string) (SszMaxSizeHint, error) {
	value = strings.TrimSpace(value)
	switch value {
	case "?":
		return SszMaxSizeHint{NoValue: true}, nil
	case "empty":
		return SszMaxSizeHint{Empty: true}, nil
	default:
		size, err := strconv.ParseUint(value, 10, 64)
		return SszMaxSizeHint{Size: size}, err
	}
}

// ValidateEmptyMax checks that every ssz-max:"empty" reaches a list or bitlist
// dimension. A limit of zero on any other type has nothing to bound, and
// accepting it would drop the constraint. It is shared by the reflection type
// cache and the code generator's parser so both read the same tags the same
// way.
//
// Only the dimension being built is settled here: a type that has an element
// leaves the following dimensions to the element's own descriptor.
func ValidateEmptyMax(typ SszType, sizeHints []SszSizeHint, maxSizeHints []SszMaxSizeHint) error {
	if len(maxSizeHints) == 0 {
		return nil
	}
	switch typ {
	case SszOptionalListType:
		// The pointer's element receives all size and max hints.
		return nil
	case SszListType, SszProgressiveListType, SszBitlistType, SszProgressiveBitlistType:
		if typ == SszBitlistType || typ == SszProgressiveBitlistType {
			for _, hint := range maxSizeHints[1:] {
				if hint.Empty {
					return sszutils.NewSszError(sszutils.ErrInvalidTag, `ssz-max:"empty" cannot apply beyond the bitlist dimension`)
				}
			}
		}
		if !maxSizeHints[0].Empty {
			return nil
		}
		if len(sizeHints) > 0 && sizeHints[0] != (SszSizeHint{Dynamic: true}) {
			return sszutils.NewSszError(sszutils.ErrInvalidTag, `ssz-max:"empty" cannot be combined with a concrete size in the same dimension`)
		}
		return nil
	case SszVectorType, SszBitvectorType, SszOptionalType:
		// The element will validate the remaining dimensions.
		maxSizeHints = maxSizeHints[:1]
	default:
		// No other type has a capacity or an element to pass a limit on to.
	}
	for _, hint := range maxSizeHints {
		if hint.Empty {
			return sszutils.NewSszError(sszutils.ErrInvalidTag, `ssz-max:"empty" only applies to lists and bitlists`)
		}
	}
	return nil
}

// getSszMaxSizeTag parses the 'ssz-max'/'ssz-bitmax' and 'dynssz-max'/'dynssz-bitmax' tag annotations from a struct field and returns
// max size hints based on these annotations. This function is integral for understanding the expected max size constraints of fields,
// particularly when dealing with slices or arrays that may have fixed or dynamic lengths specified through these tags.
//
// Parameters:
//   - ds: The dynamic specs to use for resolving spec values.
//   - field: A pointer to the reflect.StructField being examined. The field's tags are inspected to extract 'ssz-max'/'ssz-bitmax'
//     and 'dynssz-max'/'dynssz-bitmax' annotations, which provide crucial max size information for encoding or decoding processes.
//
// Returns:
//   - A slice of SszMaxSizeHint, which are derived from the parsed tag annotations. These hints inform the marshalling
//     and unmarshalling functions about the max size characteristics of the field, enabling accurate handling of both
//     static and dynamic sized elements within struct fields.
//   - An error if the tag parsing encounters issues, such as malformed annotations or unsupported specifications within
//     the tags. This ensures that max size calculations and subsequent encoding or decoding actions can rely on valid and
//     correctly interpreted max size information.
func getSszMaxSizeTag(ds sszutils.DynamicSpecs, field *reflect.StructField) ([]SszMaxSizeHint, error) {
	sszMaxSizes := []SszMaxSizeHint{}

	// parse `ssz-max` first, these are the default values used by fastssz
	if fieldSszMaxStr, fieldHasSszMax := field.Tag.Lookup("ssz-max"); fieldHasSszMax {
		for _, sszSizeStr := range strings.Split(fieldSszMaxStr, ",") {
			hint, err := parseStaticMaxHint(sszSizeStr)
			if err != nil {
				return sszMaxSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "error parsing ssz-max tag for '%v' field: %v", field.Name, err)
			}
			sszMaxSizes = append(sszMaxSizes, hint)
		}
	}

	fieldDynSszMaxStr, fieldHasDynSszMax := field.Tag.Lookup("dynssz-max")
	if fieldHasDynSszMax {
		for i, sszMaxSizeStr := range strings.Split(fieldDynSszMaxStr, ",") {
			if i < len(sszMaxSizes) && sszMaxSizes[i].Empty {
				return sszMaxSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, `ssz-max:"empty" cannot be combined with dynssz-max for field %q dimension %d`, field.Name, i)
			}
			sszMaxSizeStr = strings.TrimSpace(sszMaxSizeStr)
			sszMaxSize := SszMaxSizeHint{}
			isExpr := false

			if sszMaxSizeStr == "?" {
				sszMaxSize.NoValue = true
			} else if sszSizeInt, err := strconv.ParseUint(sszMaxSizeStr, 10, 64); err == nil {
				sszMaxSize.Size = sszSizeInt
				// A literal only repeats the static limit to fill a dimension.
				// One that differs would be served with either value depending on
				// the path taken, so the tag pair has to agree. The ssz-max:"0"
				// placeholder promises a spec value, which a literal is not.
				if i < len(sszMaxSizes) && !sszMaxSizes[i].NoValue && sszMaxSizes[i].Size != sszMaxSize.Size {
					return sszMaxSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "conflicting max tags for field %q dimension %d: dynssz-max literal %d does not repeat ssz-max %d", field.Name, i, sszMaxSize.Size, sszMaxSizes[i].Size)
				}
			} else {
				ok, specVal, err := ds.ResolveSpecValue(sszMaxSizeStr)
				if err != nil {
					return sszMaxSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "error parsing dynssz-max tag for '%v' field (%v): %v", field.Name, sszMaxSizeStr, err)
				}

				isExpr = true
				if ok {
					// dynamic value from spec
					if specVal == 0 {
						// A dynssz-max that resolves to 0 falls back to a positive
						// static ssz-max if one was given; otherwise the list
						// capacity would be 0, which we reject as invalid.
						if i < len(sszMaxSizes) && sszMaxSizes[i].Size > 0 {
							continue
						}
						return sszMaxSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "dynssz-max for field %q resolved to 0 with no positive static fallback", field.Name)
					}
					sszMaxSize.Size = specVal
					// The static tag is what a fastssz method baked in, so the
					// value only makes the dimension dynamic when it differs from
					// that fallback, or when there is no fallback to agree with.
					sszMaxSize.Custom = i >= len(sszMaxSizes) || sszMaxSizes[i].Size != specVal
				} else {
					// Unknown spec value: keep the fastssz default for this
					// dimension. A zero default is the ssz-max:"0" placeholder,
					// which is not a fallback at all -- the type said its limit
					// comes from the spec and the spec does not define it, so
					// there is no limit to encode or hash against. That is the
					// same dead end as resolving to zero, and the generated code
					// reports it too (ResolveSpecValueWithDefault).
					if i < len(sszMaxSizes) {
						if sszMaxSizes[i].Size == 0 && !sszMaxSizes[i].NoValue {
							return sszMaxSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidConstraint, "dynssz-max %q for field %q is not defined and has no positive static fallback", sszMaxSizeStr, field.Name)
						}
						sszMaxSizes[i].Expr = sszMaxSizeStr
					} else {
						// No static tag to fall back to, so the limit is whatever the
						// expression names. Record it: dropping the dimension would
						// leave a list that never declared itself unbounded.
						sszMaxSize.Expr = sszMaxSizeStr
						sszMaxSizes = append(sszMaxSizes, sszMaxSize)
					}
					continue
				}
			}

			// `?` is a placeholder: it declares the dimension unbounded rather
			// than giving it a limit. The static and dynamic tags have to agree
			// on which -- one saying `?` while the other names a limit would
			// otherwise silently drop the limit and leave a list with no hash
			// tree root.
			if i < len(sszMaxSizes) && sszMaxSizes[i].NoValue != sszMaxSize.NoValue {
				return sszMaxSizes, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "conflicting max tags for field %q dimension %d: %s", field.Name, i, placeholderMismatch("ssz-max", "dynssz-max", sszMaxSizes[i].NoValue))
			}

			if i >= len(sszMaxSizes) {
				sszMaxSizes = append(sszMaxSizes, sszMaxSize)
			} else {
				// The dynamic tag overrides the static hint entirely.
				sszMaxSizes[i] = sszMaxSize
			}

			if isExpr {
				sszMaxSizes[i].Expr = sszMaxSizeStr
			}
		}
	}

	return sszMaxSizes, nil
}

// placeholderMismatch describes a dimension whose static and dynamic tags
// disagree about being a placeholder. staticIsPlaceholder says which way round
// the disagreement runs, so the message names the tag that has to change.
func placeholderMismatch(staticTag, dynTag string, staticIsPlaceholder bool) string {
	if staticIsPlaceholder {
		return fmt.Sprintf("%s marks it `?` but %s gives it a value", staticTag, dynTag)
	}

	return fmt.Sprintf("%s gives it a value but %s marks it `?`", staticTag, dynTag)
}

func getSszIndexTag(field *reflect.StructField) (*uint16, error) {
	var sszIndex *uint16

	// ssz-index declares a field's position in a progressive container
	// (EIP-7495). Unlike ssz-size and ssz-max it is not a fastssz tag, so it
	// never arrives from foreign tooling: carrying one is what opts a container
	// into progressive merkleization.
	if fieldSszIndexStr, fieldHasSszIndex := field.Tag.Lookup("ssz-index"); fieldHasSszIndex {
		sszSizeInt, err := strconv.ParseUint(strings.TrimSpace(fieldSszIndexStr), 10, 16)
		if err != nil {
			return nil, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "error parsing ssz-index tag for '%v' field: %v", field.Name, err)
		}
		// EIP-7495 progressive containers support at most 256 active fields
		// (a larger bitvector also has no stable single-chunk mixin), and
		// union selectors are a single byte.
		if sszSizeInt > 255 {
			return nil, sszutils.NewSszErrorf(sszutils.ErrInvalidTag, "ssz-index %d for field %q exceeds the supported maximum of 255", sszSizeInt, field.Name)
		}

		index := uint16(sszSizeInt)
		sszIndex = &index
	}

	return sszIndex, nil
}

// getTagPart returns the index-th comma-separated dimension of a size tag, or
// "?" when the tag declares fewer dimensions. Surrounding whitespace is trimmed
// so `ssz-size:"8, 16"` parses like `ssz-size:"8,16"`, matching ParseTags and
// the spec-expression evaluator.
func getTagPart(parts []string, index int) string {
	if index < len(parts) {
		return strings.TrimSpace(parts[index])
	}
	return "?"
}

// rejectZeroSizeHint rejects an explicit literal ssz-size:"0" on a slice or
// string: a zero-length vector is not valid SSZ, and silently degrading to an
// unbounded list would drop the intended constraint entirely. Dynamic ("?")
// and expression-based dimensions are unaffected.
func rejectZeroSizeHint(sizeHints []SszSizeHint) error {
	if len(sizeHints) > 0 && !sizeHints[0].Dynamic && sizeHints[0].Expr == "" && sizeHints[0].Size == 0 {
		return sszutils.NewSszError(sszutils.ErrInvalidConstraint, "ssz-size 0 is not a valid vector size (zero-length vectors are illegal in SSZ)")
	}
	return nil
}

// SameSszTypes reports whether two type-hint lists declare the same SSZ type
// per dimension.
func SameSszTypes(a, b []SszTypeHint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type {
			return false
		}
	}
	return true
}

// SameHints reports whether two sets of parsed tag hints describe the same SSZ
// shape. A struct field whose joined tag reads the same as its type's
// annotation says nothing new about the type.
func SameHints(typeA, typeB []SszTypeHint, sizeA, sizeB []SszSizeHint, maxA, maxB []SszMaxSizeHint) bool {
	return slices.Equal(typeA, typeB) && slices.Equal(sizeA, sizeB) && slices.Equal(maxA, maxB)
}

// JoinFieldAnnotationTag returns the effective SSZ tag for a struct field whose
// type carries a registered annotation: the field tag is joined in front of the
// annotation tag, so a key present in both resolves to the field's value
// (reflect.StructTag.Lookup returns the first occurrence) while annotation-only
// keys still apply.
func JoinFieldAnnotationTag(fieldTag reflect.StructTag, annotationTag string) reflect.StructTag {
	if annotationTag == "" {
		return fieldTag
	}
	if fieldTag == "" {
		return reflect.StructTag(annotationTag)
	}
	return reflect.StructTag(string(fieldTag) + " " + annotationTag)
}

// joinFieldAnnotation puts the field tag in front of its type's annotation, so
// the field wins per key.
func joinFieldAnnotation(field *reflect.StructField) {
	if annTag, ok := sszutils.LookupAnnotation(field.Type); ok {
		field.Tag = JoinFieldAnnotationTag(field.Tag, annTag)
	}
}

// ParseTags parses SSZ annotations from a string in struct tag format.
// This is used for extracting SSZ annotations from sources other than
// struct fields, such as type-level annotations registered via
// sszutils.Annotate[T]().
func ParseTags(tag string) (typeHints []SszTypeHint, sizeHints []SszSizeHint, maxSizeHints []SszMaxSizeHint, err error) {
	if tag == "" {
		return nil, nil, nil, nil
	}

	structTag := reflect.StructTag(tag)

	// Parse type hints, by the rule struct fields are read with.
	typeHints, err = resolveTypeHints(structTag)
	if err != nil {
		return nil, nil, nil, err
	}

	// Parse size hints
	var sszSizeParts, sszBitsizeParts []string

	sszSizeLen := 0

	if fieldSszSizeStr, fieldHasSszSize := structTag.Lookup("ssz-size"); fieldHasSszSize {
		sszSizeParts = strings.Split(fieldSszSizeStr, ",")
		sszSizeLen = len(sszSizeParts)
	}

	if fieldSszBitsizeStr, fieldHasSszBitsize := structTag.Lookup("ssz-bitsize"); fieldHasSszBitsize {
		sszBitsizeParts = strings.Split(fieldSszBitsizeStr, ",")
		if len(sszBitsizeParts) > sszSizeLen {
			sszSizeLen = len(sszBitsizeParts)
		}
	}

	if sszSizeLen > 0 {
		for i := 0; i < sszSizeLen; i++ {
			sszSizeStr := getTagPart(sszSizeParts, i)
			sszBitsizeStr := getTagPart(sszBitsizeParts, i)

			hint := SszSizeHint{}

			switch {
			case sszBitsizeStr != "?":
				sizeInt, parseErr := strconv.ParseUint(strings.TrimSpace(sszBitsizeStr), 10, 63)
				if parseErr != nil {
					return nil, nil, nil, fmt.Errorf("error parsing ssz-size tag: %v", parseErr)
				}
				if exceedsSizeLimit(sizeInt, true) {
					return nil, nil, nil, fmt.Errorf("ssz-bitsize tag: %d bits exceed the SSZ size limit", sizeInt)
				}

				hint.Size = int64(sizeInt)
				hint.Bits = true
			case sszSizeStr != "?":
				sizeInt, parseErr := strconv.ParseUint(strings.TrimSpace(sszSizeStr), 10, 63)
				if parseErr != nil {
					return nil, nil, nil, fmt.Errorf("error parsing ssz-size tag: %v", parseErr)
				}
				if sizeInt > sszutils.MaxSszSize {
					return nil, nil, nil, fmt.Errorf("ssz-size tag: %d exceeds the SSZ size limit", sizeInt)
				}

				hint.Size = int64(sizeInt)
			default:
				hint.Dynamic = true
			}

			sizeHints = append(sizeHints, hint)
		}
	}

	// Parse dynamic size hints
	sszSizeParts, sszBitsizeParts = nil, nil
	sszSizeLen = 0

	if fieldDynSszSizeStr, fieldHasDynSszSize := structTag.Lookup("dynssz-size"); fieldHasDynSszSize {
		sszSizeParts = strings.Split(fieldDynSszSizeStr, ",")
		sszSizeLen = len(sszSizeParts)
	}

	if fieldDynSszBitsizeStr, fieldHasDynSszBitsize := structTag.Lookup("dynssz-bitsize"); fieldHasDynSszBitsize {
		sszBitsizeParts = strings.Split(fieldDynSszBitsizeStr, ",")
		if len(sszBitsizeParts) > sszSizeLen {
			sszSizeLen = len(sszBitsizeParts)
		}
	}

	if sszSizeLen > 0 {
		for i := 0; i < sszSizeLen; i++ {
			sszSizeStr := getTagPart(sszSizeParts, i)
			sszBitsizeStr := getTagPart(sszBitsizeParts, i)

			sszSize := SszSizeHint{}
			isExpr := false
			sizeExpr := "?"

			if sszBitsizeStr != "?" {
				sizeExpr = sszBitsizeStr
				sszSize.Bits = true
			} else if sszSizeStr != "?" {
				sizeExpr = sszSizeStr
			}

			// See getSszSizeTag: the placeholder and the unit have to line up in
			// both tags.
			if i < len(sizeHints) && sizeHints[i].Dynamic != (sizeExpr == "?") {
				return nil, nil, nil, fmt.Errorf("conflicting size tags for dimension %d: %s", i, placeholderMismatch("ssz-size", "dynssz-size", sizeHints[i].Dynamic))
			}
			if i < len(sizeHints) && sizeExpr != "?" && sizeHints[i].Bits != sszSize.Bits {
				return nil, nil, nil, fmt.Errorf("conflicting size units for dimension %d: the static and dynamic size tags use different units (bits vs bytes)", i)
			}

			if sizeExpr == "?" {
				sszSize.Dynamic = true
			} else if sszSizeInt, parseErr := strconv.ParseUint(sizeExpr, 10, 63); parseErr == nil {
				if exceedsSizeLimit(sszSizeInt, sszSize.Bits) {
					return nil, nil, nil, fmt.Errorf("dynssz-size tag: %d exceeds the SSZ size limit", sszSizeInt)
				}
				sszSize.Size = int64(sszSizeInt)
				// See getSszSizeTag: a literal repeats the static length.
				if i < len(sizeHints) && sizeHints[i].Size != sszSize.Size {
					return nil, nil, nil, fmt.Errorf("conflicting size tags for dimension %d: dynssz-size literal %d does not repeat ssz-size %d", i, sszSize.Size, sizeHints[i].Size)
				}
			} else {
				// An expression names a length, so the dimension is a vector;
				// only `?` declares it dynamic. Nothing resolves here, so the
				// hint records the expression and never a resolved value.
				isExpr = true

				if i < len(sizeHints) {
					// The static fallback and the expression share one hint.
					sizeHints[i].Expr = sizeExpr

					continue
				}
			}

			if i >= len(sizeHints) {
				sizeHints = append(sizeHints, sszSize)
			} else {
				// The dynamic tag overrides the static hint entirely.
				sizeHints[i] = sszSize
			}

			if isExpr {
				sizeHints[i].Expr = sizeExpr
			}
		}
	}

	// Parse max size hints
	if sszMax, ok := structTag.Lookup("ssz-max"); ok {
		for _, maxStr := range strings.Split(sszMax, ",") {
			hint, err := parseStaticMaxHint(maxStr)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("error parsing ssz-max tag: %v", err)
			}
			maxSizeHints = append(maxSizeHints, hint)
		}
	}

	// Parse dynamic max size hints
	fieldDynSszMaxStr, fieldHasDynSszMax := structTag.Lookup("dynssz-max")
	if fieldHasDynSszMax {
		for i, sszMaxSizeStr := range strings.Split(fieldDynSszMaxStr, ",") {
			sszMaxSizeStr = strings.TrimSpace(sszMaxSizeStr)
			sszMaxSize := SszMaxSizeHint{}
			isExpr := false

			if i < len(maxSizeHints) && maxSizeHints[i].Empty {
				return nil, nil, nil, fmt.Errorf(`ssz-max:"empty" cannot be combined with dynssz-max at dimension %d`, i)
			}
			// See getSszMaxSizeTag: the placeholder has to line up in both tags.
			if i < len(maxSizeHints) && maxSizeHints[i].NoValue != (sszMaxSizeStr == "?") {
				return nil, nil, nil, fmt.Errorf("conflicting max tags for dimension %d: %s", i, placeholderMismatch("ssz-max", "dynssz-max", maxSizeHints[i].NoValue))
			}

			if sszMaxSizeStr == "?" {
				sszMaxSize.NoValue = true
			} else if sszSizeInt, parseErr := strconv.ParseUint(sszMaxSizeStr, 10, 64); parseErr == nil {
				sszMaxSize.Size = sszSizeInt
				// See getSszMaxSizeTag: a literal repeats the static limit.
				if i < len(maxSizeHints) && !maxSizeHints[i].NoValue && maxSizeHints[i].Size != sszMaxSize.Size {
					return nil, nil, nil, fmt.Errorf("conflicting max tags for dimension %d: dynssz-max literal %d does not repeat ssz-max %d", i, sszMaxSize.Size, maxSizeHints[i].Size)
				}
			} else {
				// Nothing resolves here, so the hint records the expression
				// and never a resolved value.
				isExpr = true

				if i < len(maxSizeHints) {
					maxSizeHints[i].Expr = sszMaxSizeStr

					continue
				}
			}

			// The checks above leave a dimension both tags name holding the
			// same value, so only a dimension ssz-max did not name is added.
			if i >= len(maxSizeHints) {
				maxSizeHints = append(maxSizeHints, sszMaxSize)
			}

			if isExpr {
				maxSizeHints[i].Expr = sszMaxSizeStr
			}
		}
	}

	return typeHints, sizeHints, maxSizeHints, nil
}

// ParseHashTag reads the ssz-hash annotation from a tag string: the name of
// the hash algorithm a type declares for its own tree. A tag without one, or
// with an empty one, declares no hash.
func ParseHashTag(tag string) (string, bool) {
	name := reflect.StructTag(tag).Get("ssz-hash")

	return name, name != ""
}
