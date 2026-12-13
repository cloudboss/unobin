package ub

import (
	"bytes"
	"math"
	"reflect"
	"testing"
	"time"
	"unicode/utf8"
)

type fuzzTargetStruct struct {
	Name     string            `ub:"name"`
	Count    int64             `ub:"count"`
	Small    int8              `ub:"small"`
	Unsigned uint32            `ub:"unsigned"`
	Ratio    float64           `ub:"ratio"`
	Flag     bool              `ub:"flag"`
	Raw      []byte            `ub:"raw"`
	Tags     []string          `ub:"tags"`
	When     time.Time         `ub:"when"`
	Wait     time.Duration     `ub:"wait"`
	Opt      *int64            `ub:"opt"`
	Fixed    [2]int            `ub:"fixed"`
	Extra    map[string]any    `ub:",remain"`
	Labels   map[string]string `ub:"labels"`
}

func FuzzUnmarshalAndMarshal(f *testing.F) {
	seeds := []string{
		"{}",
		"{ name: 'hello', count: 42, flag: true }",
		"{ count: -9223372036854775808, ratio: -0.0 }",
		"{ 'a.b': [1, 2.5, null, 'x\\0y'] }",
		"[1, 2, 3]",
		"'hello\\nworld'",
		"null",
		"true",
		"- 5",
		"{ a.b: 1 }",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 8<<10 {
			return
		}
		var target fuzzTargetStruct
		_ = Unmarshal(data, &target)

		var anyVal any
		if err := Unmarshal(data, &anyVal); err != nil {
			return
		}
		encoded, err := Marshal(anyVal)
		if err != nil {
			t.Fatalf("Marshal failed after Unmarshal succeeded: %v (val=%#v)", err, anyVal)
		}
		var reparsed any
		if err := Unmarshal(encoded, &reparsed); err != nil {
			t.Fatalf(
				"re-Unmarshal failed: %v\nencoded=%s\noriginal=%s",
				err, encoded, data,
			)
		}
		if utf8.Valid(data) && !equalUBValue(anyVal, reparsed) {
			t.Fatalf(
				"marshal-unmarshal mismatch:\nwant=%#v\ngot =%#v\nencoded=%s",
				anyVal, reparsed, encoded,
			)
		}
	})
}

func equalUBValue(a, b any) bool {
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
			if !equalUBValue(va[i], vb[i]) {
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
			if !exists || !equalUBValue(v, other) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}

func FuzzMarshalUnmarshalFloatBits(f *testing.F) {
	f64Seeds := []float64{
		0,
		math.Copysign(0, -1),
		1,
		-1,
		math.SmallestNonzeroFloat64,
		-math.SmallestNonzeroFloat64,
		math.MaxFloat64,
		-math.MaxFloat64,
		float64(1 << 63),
		-float64(1 << 63),
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
	}
	for _, v := range f64Seeds {
		f.Add(math.Float64bits(v), math.Float32bits(float32(v)))
	}

	f.Fuzz(func(t *testing.T, bits64 uint64, bits32 uint32) {
		v64 := math.Float64frombits(bits64)
		b64, err := Marshal(v64)
		if math.IsNaN(v64) || math.IsInf(v64, 0) {
			if err == nil {
				t.Fatalf("Marshal accepted non-finite float64 %v as %s", v64, b64)
			}
		} else {
			if err != nil {
				t.Fatalf("Marshal rejected finite float64 %v: %v", v64, err)
			}
			if bytes.ContainsAny(b64, "eE") {
				t.Fatalf("Marshal emitted scientific notation for float64: %s", b64)
			}
			var got64 float64
			if err := Unmarshal(b64, &got64); err != nil {
				t.Fatalf("Unmarshal float64 %s failed: %v", b64, err)
			}
			if math.Float64bits(got64) != bits64 {
				t.Fatalf("float64 bits changed: want %x (%g), got %x (%g) via %s",
					bits64, v64, math.Float64bits(got64), got64, b64)
			}
		}

		v32 := math.Float32frombits(bits32)
		b32, err := Marshal(v32)
		if math.IsNaN(float64(v32)) || math.IsInf(float64(v32), 0) {
			if err == nil {
				t.Fatalf("Marshal accepted non-finite float32 %v as %s", v32, b32)
			}
		} else {
			if err != nil {
				t.Fatalf("Marshal rejected finite float32 %v: %v", v32, err)
			}
			if bytes.ContainsAny(b32, "eE") {
				t.Fatalf("Marshal emitted scientific notation for float32: %s", b32)
			}
			var got32 float32
			if err := Unmarshal(b32, &got32); err != nil {
				t.Fatalf("Unmarshal float32 %s failed: %v", b32, err)
			}
			if math.Float32bits(got32) != bits32 {
				t.Fatalf("float32 bits changed: want %x (%g), got %x (%g) via %s",
					bits32, v32, math.Float32bits(got32), got32, b32)
			}
		}
	})
}

func FuzzParseTag(f *testing.F) {
	f.Add("", "FieldName")
	f.Add("-", "FieldName")
	f.Add("custom,omitempty", "FieldName")
	f.Add(",remain", "Extra")
	f.Add("bad,remain,sensitive", "Extra")
	f.Add(",squash,nonpersistent", "Inner")

	f.Fuzz(func(t *testing.T, raw, goName string) {
		tag := ParseTag(raw)
		_ = tag.FieldName(goName)
		_ = tag.ValidateRemain()
		if raw == "-" && !tag.Skip {
			t.Fatalf("ParseTag(\"-\") did not set Skip")
		}
	})
}
