package engine

import (
	"math"
	"math/rand"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// maxFillDepth bounds how far Fill descends into a value graph. A recursive
// type (a pointer or list whose element reaches the type again) has no natural
// bottom, so without a budget the walk recurses until the goroutine stack
// overflows -- a fatal error that kills the fuzz worker instead of testing the
// corpus entry.
const maxFillDepth = 24

// Filler populates Go struct instances with random valid values using reflection.
// It reads SSZ struct tags to determine valid sizes for slices, bitlists, etc.
type Filler struct {
	rng         *rand.Rand
	nilChance   float64 // probability of leaving an optional/struct pointer nil
	emptyChance float64 // probability of empty slices
	maxListFill int     // cap on list elements (may be less than ssz-max)
	depth       int     // current nesting depth, bounded by maxFillDepth
}

// NewFiller creates a new random value filler.
func NewFiller(rng *rand.Rand) *Filler {
	return &Filler{
		rng:         rng,
		nilChance:   0.15,
		emptyChance: 0.10,
		maxListFill: 16,
	}
}

// SetMaxListFill sets the most elements a list is filled with before its own
// limit applies.
func (f *Filler) SetMaxListFill(n int) {
	f.maxListFill = n
}

// Fill populates the value v with random data appropriate to its type.
// v must be settable (typically obtained via reflect.ValueOf(&x).Elem()).
func (f *Filler) Fill(v reflect.Value) {
	f.fillValue(v, "")
}

// FillStruct fills a struct pointer with random values.
func (f *Filler) FillStruct(target any) {
	v := reflect.ValueOf(target)
	if v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	f.fillValue(v, "")
}

func (f *Filler) fillValue(v reflect.Value, tags string) {
	if !v.CanSet() {
		return
	}

	// Stop descending at the budget. Pointers are deliberately not stopped here:
	// fillPointer still allocates one, so a non-optional pointer field never
	// comes back nil, and the recursion terminates one level down instead.
	if f.depth >= maxFillDepth {
		switch v.Kind() { //nolint:exhaustive // only the recursing kinds need to stop
		case reflect.Struct, reflect.Array, reflect.Slice:
			return
		}
	}

	f.depth++
	defer func() { f.depth-- }()

	switch v.Kind() { //nolint:exhaustive // intentionally handles only SSZ-relevant kinds
	case reflect.Ptr:
		f.fillPointer(v, tags)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			// SSZ encodes time.Time as uint64 unix timestamp
			v.Set(reflect.ValueOf(time.Unix(f.rng.Int63n(2000000000), 0).UTC()))
			return
		}
		f.fillStructFields(v)
	case reflect.Array:
		f.fillArray(v)
	case reflect.Slice:
		f.fillSlice(v, tags)
	case reflect.Bool:
		v.SetBool(f.rng.Intn(2) == 1)
	case reflect.Uint8:
		v.SetUint(uint64(f.rng.Intn(256)))
	case reflect.Uint16:
		v.SetUint(uint64(f.rng.Intn(65536)))
	case reflect.Uint32:
		v.SetUint(uint64(f.rng.Uint32()))
	case reflect.Uint64:
		v.SetUint(f.rng.Uint64())
	case reflect.Int8:
		v.SetInt(int64(f.rng.Intn(256) - 128))
	case reflect.Int16:
		v.SetInt(int64(f.rng.Intn(65536) - 32768))
	case reflect.Int32:
		v.SetInt(int64(f.rng.Int31()))
	case reflect.Int64:
		v.SetInt(f.rng.Int63())
	case reflect.Float32:
		v.SetFloat(float64(f.randomFloat32()))
	case reflect.Float64:
		v.SetFloat(f.randomFloat64())
	}
}

func (f *Filler) fillPointer(v reflect.Value, tags string) {
	isOptional := strings.Contains(tags, `ssz-type:"optional"`)

	// For optional types, higher chance of nil
	if isOptional && f.rng.Float64() < f.nilChance*2 {
		return // leave nil
	}

	// Allocate and fill
	elemType := v.Type().Elem()
	if v.IsNil() {
		v.Set(reflect.New(elemType))
	}

	f.fillValue(v.Elem(), tags)
}

func (f *Filler) fillStructFields(v reflect.Value) {
	t := v.Type()

	// Detect a union (CompatibleUnion or Union): Variant (uint8) + Data (interface{})
	if t.NumField() == 2 {
		variantField, hasVariant := t.FieldByName("Variant")
		_, hasData := t.FieldByName("Data")
		if hasVariant && hasData && variantField.Type.Kind() == reflect.Uint8 {
			f.fillUnion(v)
			return
		}
	}

	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		fieldTags := string(field.Tag)
		f.fillValue(v.Field(i), fieldTags)
	}
}

// fillUnion fills a CompatibleUnion by picking a random variant and creating
// the appropriate typed value. It calls GetDescriptorType via reflection to
// discover available variants.
func (f *Filler) fillUnion(v reflect.Value) {
	// Call GetDescriptorType() on a pointer to the union
	ptr := reflect.New(v.Type())
	ptr.Elem().Set(v)
	method := ptr.MethodByName("GetDescriptorType")
	if !method.IsValid() {
		return
	}

	results := method.Call(nil)
	if len(results) == 0 {
		return
	}

	descType, ok := results[0].Interface().(reflect.Type)
	if !ok || descType.Kind() != reflect.Struct || descType.NumField() == 0 {
		return
	}

	// Pick a random variant
	variantIdx := f.rng.Intn(descType.NumField())
	variantType := descType.Field(variantIdx).Type

	// None is the classic union's empty option: selector zero and nil Data.
	if variantType.PkgPath() == "github.com/pk910/dynamic-ssz" && variantType.Name() == "None" {
		v.FieldByName("Variant").SetUint(0)
		v.FieldByName("Data").Set(reflect.Zero(v.FieldByName("Data").Type()))
		return
	}

	// Create and fill the variant value
	variantVal := reflect.New(variantType).Elem()
	f.fillValue(variantVal, "")

	// Set Variant and Data. The selector must address the same descriptor field
	// the data was built from, or the union rejects the value as a type mismatch.
	selector := unionSelectorBase(v.Type()) + uint64(variantIdx)
	if explicit := descType.Field(variantIdx).Tag.Get("ssz-index"); explicit != "" {
		if parsed, err := strconv.ParseUint(explicit, 10, 8); err == nil {
			selector = parsed
		}
	}
	v.FieldByName("Variant").SetUint(selector)
	v.FieldByName("Data").Set(variantVal)
}

// unionSelectorBase returns the selector of the descriptor's first variant.
// CompatibleUnion numbers its variants from 1 per EIP-8016, while a classic
// Union addresses them by their 0-based descriptor field positions.
func unionSelectorBase(unionType reflect.Type) uint64 {
	if strings.HasPrefix(unionType.Name(), "CompatibleUnion[") {
		return 1
	}

	return 0
}

func (f *Filler) fillArray(v reflect.Value) {
	elemKind := v.Type().Elem().Kind()

	if elemKind == reflect.Uint8 {
		// Byte array - fill with random bytes
		for i := range v.Len() {
			v.Index(i).SetUint(uint64(f.rng.Intn(256)))
		}
		return
	}

	if elemKind == reflect.Bool {
		// Bitvector - fill with random bits
		for i := range v.Len() {
			v.Index(i).SetBool(f.rng.Intn(2) == 1)
		}
		return
	}

	// Array of other types
	for i := range v.Len() {
		f.fillValue(v.Index(i), "")
	}
}

func (f *Filler) fillSlice(v reflect.Value, tags string) {
	elemKind := v.Type().Elem().Kind()

	// Determine max from ssz-max or ssz-size tag
	maxLen := f.parseMaxFromTags(tags)
	if maxLen == 0 {
		maxLen = 16 // fallback
	}

	// Check if fixed size via ssz-size
	fixedLen := f.parseSizeFromTags(tags)

	if elemKind == reflect.Bool {
		// Bitlist - max is in bits
		return // leave nil/empty for now, bitlists are complex
	}

	isBitlist := f.isByteBitlist(tags)

	// For byte bitlists, ssz-max is in bits — convert to max byte length.
	if isBitlist {
		// maxLen data bits + 1 sentinel bit, rounded up to bytes.
		maxLen = (maxLen + 8) / 8
	}

	// ~5% chance of deliberately exceeding the limit to exercise error paths.
	exceedLimit := fixedLen == 0 && f.rng.Intn(20) == 0

	// Determine actual length
	var length int
	switch {
	case fixedLen > 0:
		length = fixedLen
	case f.rng.Float64() < f.emptyChance:
		length = 0
	default:
		// Cap at maxListFill for performance
		capMax := maxLen
		if capMax > f.maxListFill {
			capMax = f.maxListFill
		}
		length = f.rng.Intn(capMax + 1)
		if exceedLimit && capMax > 0 {
			// Overshoot by 1 to 2x the limit.
			length = capMax + 1 + f.rng.Intn(capMax)
		}
	}

	if length == 0 {
		v.Set(reflect.MakeSlice(v.Type(), 0, 0))
		return
	}

	slice := reflect.MakeSlice(v.Type(), length, length)

	if elemKind == reflect.Uint8 {
		// Byte slice - fill with random bytes
		for i := range length {
			slice.Index(i).SetUint(uint64(f.rng.Intn(256)))
		}
		// For bitlist []byte fields, ensure the sentinel bit is set in the last byte.
		// Usually clamp the bit count to the ssz-max limit; when exceeding,
		// allow an unconstrained sentinel position.
		if isBitlist && length > 0 {
			maxSentinelPos := 7
			if !exceedLimit {
				maxBits := f.parseMaxFromTags(tags) // original bit limit
				// Clamp so that bitCount = 8*(length-1) + sentinelPos <= maxBits.
				if maxBits > 0 {
					allowed := maxBits - 8*(length-1)
					if allowed < maxSentinelPos+1 {
						maxSentinelPos = allowed
					}
					if maxSentinelPos < 0 {
						maxSentinelPos = 0
					}
				}
			}
			sentinelPos := f.rng.Intn(maxSentinelPos + 1)
			// Clear bits at and above sentinel, then set the sentinel bit.
			lastByte := uint8(slice.Index(length-1).Uint()) & ((1 << sentinelPos) - 1)
			lastByte |= 1 << sentinelPos
			slice.Index(length - 1).SetUint(uint64(lastByte))
		}
	} else {
		for i := range length {
			f.fillValue(slice.Index(i), "")
		}
	}

	v.Set(slice)
}

func (f *Filler) isByteBitlist(tags string) bool {
	return strings.Contains(tags, `ssz-type:"bitlist"`) || strings.Contains(tags, `ssz-type:"progressive-bitlist"`)
}

func (f *Filler) parseMaxFromTags(tags string) int {
	return f.parseIntTag(tags, "ssz-max")
}

func (f *Filler) parseSizeFromTags(tags string) int {
	return f.parseIntTag(tags, "ssz-size")
}

func (f *Filler) parseIntTag(tags, key string) int {
	// Look for key:"value" in the tag string
	idx := strings.Index(tags, key+":\"")
	if idx < 0 {
		return 0
	}
	start := idx + len(key) + 2 // skip key:"
	end := strings.Index(tags[start:], "\"")
	if end < 0 {
		return 0
	}
	valStr := tags[start : start+end]
	// Handle comma-separated values (e.g., "32,32") - take first
	if commaIdx := strings.Index(valStr, ","); commaIdx >= 0 {
		valStr = valStr[:commaIdx]
	}
	val, err := strconv.Atoi(valStr)
	if err != nil {
		return 0
	}
	return val
}

func (f *Filler) randomFloat32() float32 {
	// Mix of interesting values
	roll := f.rng.Intn(10)
	switch roll {
	case 0:
		return 0
	case 1:
		return 1.0
	case 2:
		return -1.0
	case 3:
		return float32(math.SmallestNonzeroFloat32)
	case 4:
		return float32(math.MaxFloat32)
	default:
		return f.rng.Float32()*200 - 100
	}
}

func (f *Filler) randomFloat64() float64 {
	roll := f.rng.Intn(10)
	switch roll {
	case 0:
		return 0
	case 1:
		return 1.0
	case 2:
		return -1.0
	case 3:
		return math.SmallestNonzeroFloat64
	case 4:
		return math.MaxFloat64
	default:
		return f.rng.Float64()*200 - 100
	}
}
