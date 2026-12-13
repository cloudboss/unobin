package document

import (
	"math"
	"reflect"
	"testing"
	"unicode/utf8"

	"github.com/cloudboss/unobin/internal/fuzzgen"
	"github.com/cloudboss/unobin/internal/jsonvalue"
)

func FuzzDecodeYAML(f *testing.F) {
	seeds := []string{
		"a: 1\nb: [true, null, -0, 1.5]\n",
		"a: &x [1, 2]\nb: *x\n",
		"---\na: 1\n---\nb: 2\n",
		"a: -0xFF\n",
		"a: !!str 123\n",
		"a: .inf\n",
		"a: .nan\n",
		"a: 1\na: 2\n",
		"null\n",
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 16<<10 {
			return
		}
		if val, err := DecodeYAML(text); err == nil {
			assertValidDocumentValue(t, val)
			encoded, err := EncodeYAML(val)
			if err != nil {
				t.Fatalf("EncodeYAML failed on decoded YAML value: %v (val=%#v)", err, val)
			}
			reparsed, err := DecodeYAML(encoded)
			if err != nil {
				t.Fatalf("re-DecodeYAML failed: %v\nencoded:\n%s", err, encoded)
			}
			if !equalDocumentValue(val, reparsed) {
				t.Fatalf(
					"YAML encode-decode mismatch:\nwant=%#v\ngot =%#v\nencoded:\n%s",
					val, reparsed, encoded,
				)
			}
		}
		if docs, err := DecodeYAMLAll(text); err == nil {
			for _, doc := range docs {
				assertValidDocumentValue(t, doc)
			}
		}
	})
}

func FuzzEncodeYAMLInverse(f *testing.F) {
	f.Add([]byte{4, 5, '-', '0', 'x', 'F', 'F'})
	f.Add([]byte{4, 5, '+', '0', 'o', '1', '7'})
	f.Add([]byte{4, 2, '-', '0'})
	f.Add([]byte{4, 4, '.', 'i', 'n', 'f'})
	f.Add([]byte{4, 1, '~'})
	f.Add([]byte{3, 0, 0, 0, 0, 0, 0, 0, 0x80})

	f.Fuzz(func(t *testing.T, raw []byte) {
		cur := fuzzgen.New(raw)
		val := buildDocumentValue(cur, 3)

		encoded, err := EncodeYAML(val)
		if err != nil {
			t.Fatalf("EncodeYAML failed on valid value %#v: %v", val, err)
		}
		decoded, err := DecodeYAML(encoded)
		if err != nil {
			t.Fatalf("DecodeYAML failed on EncodeYAML output: %v\nval=%#v\nencoded:\n%s",
				err, val, encoded)
		}
		if !equalDocumentValue(val, decoded) {
			t.Fatalf(
				"EncodeYAML-DecodeYAML type/value mismatch:\nwant=%#v\ngot =%#v\nencoded:\n%s",
				val, decoded, encoded,
			)
		}
	})
}

func FuzzDecodeJSON(f *testing.F) {
	seeds := []string{
		`{"a":1,"b":[true,null,-0,1.5]}`,
		`{"a":9223372036854775807,"b":-9223372036854775808}`,
		`{"a":1e400}`,
		`{"a":1e-4000}`,
		`{"a":1,"a":2}`,
		`{"\uD800":1}`,
		`[1,2,3]`,
		`"hello"`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, text string) {
		if len(text) > 16<<10 {
			return
		}
		val, err := DecodeJSON(text)
		if err != nil {
			return
		}
		assertValidDocumentValue(t, val)
		encoded, err := jsonvalue.Marshal(val)
		if err != nil {
			t.Fatalf("jsonvalue.Marshal failed on decoded JSON: %v", err)
		}
		reparsed, err := DecodeJSON(string(encoded))
		if err != nil {
			t.Fatalf("re-DecodeJSON failed: %v\nencoded=%s", err, encoded)
		}
		if !equalDocumentValue(val, reparsed) {
			t.Fatalf(
				"JSON encode-decode mismatch:\nwant=%#v\ngot =%#v\nencoded=%s",
				val, reparsed, encoded,
			)
		}
	})
}

func assertValidDocumentValue(t *testing.T, val any) {
	t.Helper()
	switch v := val.(type) {
	case nil, bool, int64:
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("decoded non-finite float64: %v", v)
		}
	case string:
		if !utf8.ValidString(v) {
			t.Fatalf("decoded invalid UTF-8 string: %q", v)
		}
	case []any:
		for _, item := range v {
			assertValidDocumentValue(t, item)
		}
	case map[string]any:
		for k, item := range v {
			if !utf8.ValidString(k) {
				t.Fatalf("decoded invalid UTF-8 key: %q", k)
			}
			assertValidDocumentValue(t, item)
		}
	default:
		t.Fatalf("unexpected decoded value type %T", val)
	}
}

func buildDocumentValue(cur *fuzzgen.Cursor, depth int) any {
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
		s := cur.String(160)
		if !utf8.ValidString(s) {
			return cur.Ident(8)
		}
		return s
	case 5:
		n := cur.Count(4)
		list := make([]any, n)
		for i := range n {
			list[i] = buildDocumentValue(cur, depth-1)
		}
		return list
	default:
		n := cur.Count(4)
		m := make(map[string]any, n)
		for range n {
			k := cur.String(160)
			if !utf8.ValidString(k) {
				k = cur.Ident(6)
			}
			m[k] = buildDocumentValue(cur, depth-1)
		}
		return m
	}
}

func equalDocumentValue(a, b any) bool {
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
			if !equalDocumentValue(va[i], vb[i]) {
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
			if !exists || !equalDocumentValue(v, other) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a, b)
}
