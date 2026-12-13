package jsonvalue

import (
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"strconv"
	"strings"
)

type jsonFloat float64

func (f jsonFloat) MarshalJSON() ([]byte, error) {
	return marshalFloat(float64(f), 64)
}

type jsonFloat32 float32

func (f jsonFloat32) MarshalJSON() ([]byte, error) {
	return marshalFloat(float64(f), 32)
}

func marshalFloat(f float64, bitSize int) ([]byte, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("json: unsupported value: %v", f)
	}
	abs := math.Abs(f)
	format := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	text := strconv.FormatFloat(f, format, -1, bitSize)
	if !strings.ContainsAny(text, ".eE") {
		text += ".0"
	}
	return []byte(text), nil
}

// PrepareValue returns a value that marshals floating-point numbers with a
// decimal point or exponent so CoerceNumbers restores them as float64.
func PrepareValue(v any) any {
	out, _ := prepareValue(v)
	return out
}

// PrepareMap returns a map whose nested floating-point numbers marshal with a
// decimal point or exponent.
func PrepareMap(m map[string]any) map[string]any {
	out, _ := prepareMap(m)
	return out
}

// Marshal encodes v to JSON while preserving float values as decimal or
// exponent tokens.
func Marshal(v any) ([]byte, error) {
	return json.Marshal(PrepareValue(v))
}

func prepareMap(m map[string]any) (map[string]any, bool) {
	if len(m) == 0 {
		return m, false
	}
	var out map[string]any
	for k, v := range m {
		prepared, changed := prepareValue(v)
		if changed && out == nil {
			out = make(map[string]any, len(m))
			maps.Copy(out, m)
		}
		if out != nil {
			out[k] = prepared
		}
	}
	if out == nil {
		return m, false
	}
	return out, true
}

func prepareSlice(s []any) ([]any, bool) {
	if len(s) == 0 {
		return s, false
	}
	var out []any
	for i, elem := range s {
		prepared, changed := prepareValue(elem)
		if changed && out == nil {
			out = make([]any, len(s))
			copy(out, s[:i])
		}
		if out != nil {
			out[i] = prepared
		}
	}
	if out == nil {
		return s, false
	}
	return out, true
}

func prepareValue(v any) (any, bool) {
	switch val := v.(type) {
	case nil, bool, string,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		[]byte:
		return v, false
	case float64:
		return jsonFloat(val), true
	case float32:
		return jsonFloat32(val), true
	case map[string]any:
		return prepareMap(val)
	case []any:
		return prepareSlice(val)
	case json.Marshaler, encoding.TextMarshaler:
		return v, false
	default:
		return prepareReflect(v)
	}
}

func prepareReflect(v any) (any, bool) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return v, false
	}
	switch rv.Kind() {
	case reflect.Slice:
		if rv.IsNil() || rv.Type().Elem().Kind() == reflect.Uint8 {
			return v, false
		}
		return prepareReflectList(rv, v)
	case reflect.Array:
		return prepareReflectList(rv, v)
	case reflect.Map:
		if rv.IsNil() || rv.Type().Key().Kind() != reflect.String {
			return v, false
		}
		return prepareReflectMap(rv, v)
	default:
		return v, false
	}
}

func prepareReflectList(rv reflect.Value, orig any) (any, bool) {
	n := rv.Len()
	if n == 0 {
		return orig, false
	}
	var out []any
	for i := range n {
		elem := rv.Index(i).Interface()
		prepared, changed := prepareValue(elem)
		if changed && out == nil {
			out = make([]any, n)
			for j := range i {
				out[j] = rv.Index(j).Interface()
			}
		}
		if out != nil {
			out[i] = prepared
		}
	}
	if out == nil {
		return orig, false
	}
	return out, true
}

func prepareReflectMap(rv reflect.Value, orig any) (any, bool) {
	if rv.Len() == 0 {
		return orig, false
	}
	changedAny := false
	out := make(map[string]any, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		k := iter.Key().String()
		prepared, changed := prepareValue(iter.Value().Interface())
		if changed {
			changedAny = true
		}
		out[k] = prepared
	}
	if !changedAny {
		return orig, false
	}
	return out, true
}
