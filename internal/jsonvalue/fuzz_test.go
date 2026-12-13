package jsonvalue

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudboss/unobin/internal/fuzzgen"
)

func FuzzCheckStrictVsStored(f *testing.F) {
	f.Add([]byte(`{"a":1,"b":[true,null,-0,1.5]}`))
	f.Add([]byte(`{"a":1,"a":2}`))
	f.Add([]byte(`{"\u0061":1,"a":2}`))
	f.Add([]byte(`{"\uD800":1}`))
	f.Add([]byte(strings.Repeat("[", 256) + strings.Repeat("]", 256)))
	f.Add([]byte(strings.Repeat("[", 257) + strings.Repeat("]", 257)))
	f.Add([]byte(`1 2`))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		strictErr := CheckStrict(data)
		storedErr := CheckStored(data)
		if strictErr == nil && storedErr != nil {
			t.Fatalf("CheckStrict succeeded but CheckStored failed: %v", storedErr)
		}
		if strictErr == nil {
			if depth := jsonNestingDepth(data); depth > maxStrictDepth {
				t.Fatalf("CheckStrict accepted nesting depth %d > %d", depth, maxStrictDepth)
			}
		}
	})
}

func jsonNestingDepth(data []byte) int {
	depth, maxDepth := 0, 0
	inString, escaped := false, false
	for _, b := range data {
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch b {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch b {
		case '"':
			inString = true
		case '[', '{':
			depth++
			if depth > maxDepth {
				maxDepth = depth
			}
		case ']', '}':
			depth--
		}
	}
	return maxDepth
}

func FuzzMarshalCoerceInverse(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	f.Add([]byte{0xff, 0x00, 0x80, 0x7f, 0x02, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00})

	f.Fuzz(func(t *testing.T, raw []byte) {
		cur := fuzzgen.New(raw)
		m := buildFuzzMap(cur, 3)

		encoded, err := Marshal(m)
		if err != nil {
			t.Fatalf("Marshal failed on valid map: %v", err)
		}
		if err := CheckStrict(encoded); err != nil {
			t.Fatalf("CheckStrict rejected Marshal output: %v\njson=%s", err, encoded)
		}

		dec := json.NewDecoder(bytes.NewReader(encoded))
		dec.UseNumber()
		var decoded map[string]any
		if err := dec.Decode(&decoded); err != nil {
			t.Fatalf("Decode failed on Marshal output: %v", err)
		}
		coerced := CoerceNumbers(decoded)
		if !equalJSONValue(m, coerced) {
			t.Fatalf("Marshal-Coerce mismatch:\nwant=%#v\ngot =%#v\njson=%s", m, coerced, encoded)
		}
	})
}

func buildFuzzMap(cur *fuzzgen.Cursor, depth int) map[string]any {
	n := cur.Count(5)
	out := make(map[string]any, n)
	for range n {
		k := cur.Ident(6)
		out[k] = buildFuzzValue(cur, depth-1)
	}
	return out
}

func buildFuzzValue(cur *fuzzgen.Cursor, depth int) any {
	kind := cur.Intn(7)
	if depth <= 0 && kind >= 5 {
		kind = cur.Intn(5)
	}
	switch kind {
	case 0:
		return nil
	case 1:
		return cur.Bool()
	case 2:
		return cur.Int64()
	case 3:
		v := cur.Float64()
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return math.Copysign(0, -1)
		}
		return v
	case 4:
		return cur.Ident(10)
	case 5:
		n := cur.Count(4)
		list := make([]any, n)
		for i := range n {
			list[i] = buildFuzzValue(cur, depth-1)
		}
		return list
	default:
		return buildFuzzMap(cur, depth-1)
	}
}

func equalJSONValue(a, b any) bool {
	if fa, ok := a.(float64); ok {
		fb, ok := b.(float64)
		if !ok {
			return false
		}
		return math.Float64bits(fa) == math.Float64bits(fb)
	}
	switch va := a.(type) {
	case []any:
		vb, ok := b.([]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for i := range va {
			if !equalJSONValue(va[i], vb[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		vb, ok := b.(map[string]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for k, v := range va {
			other, exists := vb[k]
			if !exists || !equalJSONValue(v, other) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}
