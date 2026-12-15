// Package iot provides zero-dependency IoT protocol primitives for KilatGo,
// including RFC 8949 CBOR serialization, an MQTT v3.1.1 broker/client with
// HTTP SSE bridging, an RFC 7252 CoAP over UDP server, Device Shadow state
// management, and OTA firmware delivery.
package iot

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
)

// CBOR major types (RFC 8949 Section 3.1).
const (
	cborMajorUint   byte = 0 << 5
	cborMajorNegInt byte = 1 << 5
	cborMajorBytes  byte = 2 << 5
	cborMajorText   byte = 3 << 5
	cborMajorArray  byte = 4 << 5
	cborMajorMap    byte = 5 << 5
	cborMajorTag    byte = 6 << 5
	cborMajorSimple byte = 7 << 5
)

const (
	cborFalse     byte = cborMajorSimple | 20
	cborTrue      byte = cborMajorSimple | 21
	cborNull      byte = cborMajorSimple | 22
	cborUndefined byte = cborMajorSimple | 23
	cborFloat16   byte = cborMajorSimple | 25
	cborFloat32   byte = cborMajorSimple | 26
	cborFloat64   byte = cborMajorSimple | 27
	cborBreak     byte = cborMajorSimple | 31
)

var (
	// ErrCBORTruncated indicates the CBOR input ended unexpectedly.
	ErrCBORTruncated = errors.New("iot/cbor: unexpected end of data")
	// ErrCBORInvalid indicates malformed or unsupported CBOR data.
	ErrCBORInvalid = errors.New("iot/cbor: invalid data")
)

// MarshalCBOR encodes v into RFC 8949 CBOR bytes.
// Supported types include nil, bool, signed/unsigned integers, float32/float64,
// string, []byte, slices/arrays, and maps (including map[string]any and map[any]any).
func MarshalCBOR(v any) ([]byte, error) {
	var buf []byte
	var err error
	buf, err = appendCBOR(buf, v)
	if err != nil {
		return nil, err
	}
	return buf, nil
}

func appendCBOR(buf []byte, v any) ([]byte, error) {
	if v == nil {
		return append(buf, cborNull), nil
	}

	switch val := v.(type) {
	case bool:
		if val {
			return append(buf, cborTrue), nil
		}
		return append(buf, cborFalse), nil
	case int:
		return appendCBORInt(buf, int64(val)), nil
	case int8:
		return appendCBORInt(buf, int64(val)), nil
	case int16:
		return appendCBORInt(buf, int64(val)), nil
	case int32:
		return appendCBORInt(buf, int64(val)), nil
	case int64:
		return appendCBORInt(buf, val), nil
	case uint:
		return appendCBORHead(buf, cborMajorUint, uint64(val)), nil
	case uint8:
		return appendCBORHead(buf, cborMajorUint, uint64(val)), nil
	case uint16:
		return appendCBORHead(buf, cborMajorUint, uint64(val)), nil
	case uint32:
		return appendCBORHead(buf, cborMajorUint, uint64(val)), nil
	case uint64:
		return appendCBORHead(buf, cborMajorUint, val), nil
	case float32:
		buf = append(buf, cborFloat32)
		return binary.BigEndian.AppendUint32(buf, math.Float32bits(val)), nil
	case float64:
		buf = append(buf, cborFloat64)
		return binary.BigEndian.AppendUint64(buf, math.Float64bits(val)), nil
	case []byte:
		buf = appendCBORHead(buf, cborMajorBytes, uint64(len(val)))
		return append(buf, val...), nil
	case string:
		buf = appendCBORHead(buf, cborMajorText, uint64(len(val)))
		return append(buf, val...), nil
	case []any:
		buf = appendCBORHead(buf, cborMajorArray, uint64(len(val)))
		var err error
		for _, elem := range val {
			buf, err = appendCBOR(buf, elem)
			if err != nil {
				return nil, err
			}
		}
		return buf, nil
	case map[string]any:
		buf = appendCBORHead(buf, cborMajorMap, uint64(len(val)))
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var err error
		for _, k := range keys {
			buf = appendCBORHead(buf, cborMajorText, uint64(len(k)))
			buf = append(buf, k...)
			buf, err = appendCBOR(buf, val[k])
			if err != nil {
				return nil, err
			}
		}
		return buf, nil
	case map[any]any:
		buf = appendCBORHead(buf, cborMajorMap, uint64(len(val)))
		type kv struct {
			keyBytes []byte
			val      any
		}
		entries := make([]kv, 0, len(val))
		for k, elem := range val {
			kb, err := appendCBOR(nil, k)
			if err != nil {
				return nil, err
			}
			entries = append(entries, kv{keyBytes: kb, val: elem})
		}
		sort.Slice(entries, func(i, j int) bool {
			return string(entries[i].keyBytes) < string(entries[j].keyBytes)
		})
		var err error
		for _, e := range entries {
			buf = append(buf, e.keyBytes...)
			buf, err = appendCBOR(buf, e.val)
			if err != nil {
				return nil, err
			}
		}
		return buf, nil
	}

	// Fallback via reflect for typed slices, arrays, and maps.
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return append(buf, cborNull), nil
		}
		return appendCBOR(buf, rv.Elem().Interface())
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return append(buf, cborNull), nil
		}
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			b := make([]byte, rv.Len())
			reflect.Copy(reflect.ValueOf(b), rv)
			buf = appendCBORHead(buf, cborMajorBytes, uint64(len(b)))
			return append(buf, b...), nil
		}
		n := rv.Len()
		buf = appendCBORHead(buf, cborMajorArray, uint64(n))
		var err error
		for i := 0; i < n; i++ {
			buf, err = appendCBOR(buf, rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
		}
		return buf, nil
	case reflect.Map:
		if rv.IsNil() {
			return append(buf, cborNull), nil
		}
		n := rv.Len()
		buf = appendCBORHead(buf, cborMajorMap, uint64(n))
		type kv struct {
			keyBytes []byte
			val      any
		}
		entries := make([]kv, 0, n)
		iter := rv.MapRange()
		for iter.Next() {
			kb, err := appendCBOR(nil, iter.Key().Interface())
			if err != nil {
				return nil, err
			}
			entries = append(entries, kv{keyBytes: kb, val: iter.Value().Interface()})
		}
		sort.Slice(entries, func(i, j int) bool {
			return string(entries[i].keyBytes) < string(entries[j].keyBytes)
		})
		var err error
		for _, e := range entries {
			buf = append(buf, e.keyBytes...)
			buf, err = appendCBOR(buf, e.val)
			if err != nil {
				return nil, err
			}
		}
		return buf, nil
	default:
		return nil, fmt.Errorf("iot/cbor: unsupported type %T", v)
	}
}

func appendCBORInt(buf []byte, n int64) []byte {
	if n >= 0 {
		return appendCBORHead(buf, cborMajorUint, uint64(n))
	}
	// RFC 8949: negative integer value is -1 - arg, so arg = -(n + 1)
	// Using uint64(-(n + 1)) avoids overflow when n == math.MinInt64.
	return appendCBORHead(buf, cborMajorNegInt, uint64(-(n + 1)))
}

func appendCBORHead(buf []byte, major byte, val uint64) []byte {
	switch {
	case val < 24:
		return append(buf, major|byte(val))
	case val <= math.MaxUint8:
		return append(buf, major|24, byte(val))
	case val <= math.MaxUint16:
		buf = append(buf, major|25)
		return binary.BigEndian.AppendUint16(buf, uint16(val))
	case val <= math.MaxUint32:
		buf = append(buf, major|26)
		return binary.BigEndian.AppendUint32(buf, uint32(val))
	default:
		buf = append(buf, major|27)
		return binary.BigEndian.AppendUint64(buf, val)
	}
}

// UnmarshalCBOR decodes RFC 8949 CBOR bytes into Go values:
//   - integers in [math.MinInt64, math.MaxInt64] -> int64 (unsigned > MaxInt64 -> uint64)
//   - floats (16/32/64-bit) -> float64
//   - text strings -> string
//   - byte strings -> []byte
//   - booleans -> bool
//   - null/undefined -> nil
//   - arrays -> []any
//   - maps -> map[string]any (if all keys are strings) or map[any]any
func UnmarshalCBOR(data []byte) (any, error) {
	if len(data) == 0 {
		return nil, ErrCBORTruncated
	}
	v, rest, err := decodeCBOR(data)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: %d trailing bytes", ErrCBORInvalid, len(rest))
	}
	return v, nil
}

func decodeCBOR(data []byte) (any, []byte, error) {
	if len(data) == 0 {
		return nil, nil, ErrCBORTruncated
	}
	ib := data[0]
	major := ib & 0xe0
	add := ib & 0x1f

	switch major {
	case cborMajorUint:
		arg, rest, err := readCBORArg(data[1:], add)
		if err != nil {
			return nil, nil, err
		}
		if arg <= math.MaxInt64 {
			return int64(arg), rest, nil
		}
		return arg, rest, nil

	case cborMajorNegInt:
		arg, rest, err := readCBORArg(data[1:], add)
		if err != nil {
			return nil, nil, err
		}
		if arg > math.MaxInt64 {
			return nil, nil, fmt.Errorf("%w: negative integer underflow", ErrCBORInvalid)
		}
		return -1 - int64(arg), rest, nil

	case cborMajorBytes:
		if add == 31 {
			return decodeCBORIndefiniteBytes(data[1:])
		}
		arg, rest, err := readCBORArg(data[1:], add)
		if err != nil {
			return nil, nil, err
		}
		if arg > uint64(len(rest)) {
			return nil, nil, ErrCBORTruncated
		}
		out := make([]byte, int(arg))
		copy(out, rest[:int(arg)])
		return out, rest[int(arg):], nil

	case cborMajorText:
		if add == 31 {
			return decodeCBORIndefiniteText(data[1:])
		}
		arg, rest, err := readCBORArg(data[1:], add)
		if err != nil {
			return nil, nil, err
		}
		if arg > uint64(len(rest)) {
			return nil, nil, ErrCBORTruncated
		}
		return string(rest[:int(arg)]), rest[int(arg):], nil

	case cborMajorArray:
		if add == 31 {
			rest := data[1:]
			var out []any
			for {
				if len(rest) == 0 {
					return nil, nil, ErrCBORTruncated
				}
				if rest[0] == cborBreak {
					return out, rest[1:], nil
				}
				elem, next, err := decodeCBOR(rest)
				if err != nil {
					return nil, nil, err
				}
				out = append(out, elem)
				rest = next
			}
		}
		arg, rest, err := readCBORArg(data[1:], add)
		if err != nil {
			return nil, nil, err
		}
		if arg > uint64(len(rest)) {
			return nil, nil, ErrCBORTruncated
		}
		out := make([]any, 0, int(arg))
		for i := uint64(0); i < arg; i++ {
			elem, next, err := decodeCBOR(rest)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, elem)
			rest = next
		}
		return out, rest, nil

	case cborMajorMap:
		if add == 31 {
			rest := data[1:]
			var pairs [][2]any
			allStrings := true
			for {
				if len(rest) == 0 {
					return nil, nil, ErrCBORTruncated
				}
				if rest[0] == cborBreak {
					return buildCBORMap(pairs, allStrings), rest[1:], nil
				}
				k, next, err := decodeCBOR(rest)
				if err != nil {
					return nil, nil, err
				}
				if _, ok := k.(string); !ok {
					allStrings = false
				}
				v, next2, err := decodeCBOR(next)
				if err != nil {
					return nil, nil, err
				}
				pairs = append(pairs, [2]any{k, v})
				rest = next2
			}
		}
		arg, rest, err := readCBORArg(data[1:], add)
		if err != nil {
			return nil, nil, err
		}
		if arg*2 > uint64(len(rest)) {
			return nil, nil, ErrCBORTruncated
		}
		pairs := make([][2]any, 0, int(arg))
		allStrings := true
		for i := uint64(0); i < arg; i++ {
			k, next, err := decodeCBOR(rest)
			if err != nil {
				return nil, nil, err
			}
			if _, ok := k.(string); !ok {
				allStrings = false
			}
			v, next2, err := decodeCBOR(next)
			if err != nil {
				return nil, nil, err
			}
			pairs = append(pairs, [2]any{k, v})
			rest = next2
		}
		return buildCBORMap(pairs, allStrings), rest, nil

	case cborMajorTag:
		_, rest, err := readCBORArg(data[1:], add)
		if err != nil {
			return nil, nil, err
		}
		return decodeCBOR(rest)

	case cborMajorSimple:
		rest := data[1:]
		switch add {
		case 20:
			return false, rest, nil
		case 21:
			return true, rest, nil
		case 22, 23:
			return nil, rest, nil
		case 24:
			if len(rest) < 1 {
				return nil, nil, ErrCBORTruncated
			}
			return rest[0], rest[1:], nil
		case 25:
			if len(rest) < 2 {
				return nil, nil, ErrCBORTruncated
			}
			h := binary.BigEndian.Uint16(rest[:2])
			return float16ToFloat64(h), rest[2:], nil
		case 26:
			if len(rest) < 4 {
				return nil, nil, ErrCBORTruncated
			}
			bits := binary.BigEndian.Uint32(rest[:4])
			return float64(math.Float32frombits(bits)), rest[4:], nil
		case 27:
			if len(rest) < 8 {
				return nil, nil, ErrCBORTruncated
			}
			bits := binary.BigEndian.Uint64(rest[:8])
			return math.Float64frombits(bits), rest[8:], nil
		default:
			if add < 20 {
				return add, rest, nil
			}
			return nil, nil, fmt.Errorf("%w: unsupported simple value %d", ErrCBORInvalid, add)
		}
	}

	return nil, nil, ErrCBORInvalid
}

func buildCBORMap(pairs [][2]any, allStrings bool) any {
	if allStrings {
		m := make(map[string]any, len(pairs))
		for _, p := range pairs {
			m[p[0].(string)] = p[1]
		}
		return m
	}
	m := make(map[any]any, len(pairs))
	for _, p := range pairs {
		m[p[0]] = p[1]
	}
	return m
}

func decodeCBORIndefiniteBytes(rest []byte) ([]byte, []byte, error) {
	var out []byte
	for {
		if len(rest) == 0 {
			return nil, nil, ErrCBORTruncated
		}
		if rest[0] == cborBreak {
			return out, rest[1:], nil
		}
		if rest[0]&0xe0 != cborMajorBytes || rest[0]&0x1f == 31 {
			return nil, nil, fmt.Errorf("%w: invalid chunk in indefinite byte string", ErrCBORInvalid)
		}
		chunk, next, err := decodeCBOR(rest)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, chunk.([]byte)...)
		rest = next
	}
}

func decodeCBORIndefiniteText(rest []byte) (string, []byte, error) {
	var out []byte
	for {
		if len(rest) == 0 {
			return "", nil, ErrCBORTruncated
		}
		if rest[0] == cborBreak {
			return string(out), rest[1:], nil
		}
		if rest[0]&0xe0 != cborMajorText || rest[0]&0x1f == 31 {
			return "", nil, fmt.Errorf("%w: invalid chunk in indefinite text string", ErrCBORInvalid)
		}
		chunk, next, err := decodeCBOR(rest)
		if err != nil {
			return "", nil, err
		}
		out = append(out, chunk.(string)...)
		rest = next
	}
}

func readCBORArg(data []byte, add byte) (uint64, []byte, error) {
	switch {
	case add < 24:
		return uint64(add), data, nil
	case add == 24:
		if len(data) < 1 {
			return 0, nil, ErrCBORTruncated
		}
		return uint64(data[0]), data[1:], nil
	case add == 25:
		if len(data) < 2 {
			return 0, nil, ErrCBORTruncated
		}
		return uint64(binary.BigEndian.Uint16(data[:2])), data[2:], nil
	case add == 26:
		if len(data) < 4 {
			return 0, nil, ErrCBORTruncated
		}
		return uint64(binary.BigEndian.Uint32(data[:4])), data[4:], nil
	case add == 27:
		if len(data) < 8 {
			return 0, nil, ErrCBORTruncated
		}
		return binary.BigEndian.Uint64(data[:8]), data[8:], nil
	default:
		return 0, nil, fmt.Errorf("%w: invalid additional info %d", ErrCBORInvalid, add)
	}
}

func float16ToFloat64(h uint16) float64 {
	sign := uint32(h>>15) << 31
	exp := uint32((h >> 10) & 0x1f)
	frac := uint32(h & 0x03ff)

	switch exp {
	case 0:
		if frac == 0 {
			return float64(math.Float32frombits(sign))
		}
		// Subnormal
		val := float64(frac) * math.Exp2(-24)
		if sign != 0 {
			return -val
		}
		return val
	case 0x1f:
		if frac == 0 {
			if sign != 0 {
				return math.Inf(-1)
			}
			return math.Inf(1)
		}
		return math.NaN()
	default:
		bits := sign | ((exp + (127 - 15)) << 23) | (frac << 13)
		return float64(math.Float32frombits(bits))
	}
}
