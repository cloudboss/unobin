package ub

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
)

func TestMarshalAtoms(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{name: "nil", in: nil, want: "null"},
		{name: "true", in: true, want: "true"},
		{name: "false", in: false, want: "false"},
		{name: "int", in: 42, want: "42"},
		{name: "int64", in: int64(-7), want: "-7"},
		{name: "uint", in: uint(9), want: "9"},
		{name: "float64", in: 3.5, want: "3.5"},
		{name: "float64 integral", in: float64(3), want: "3.0"},
		{name: "float64 zero", in: float64(0), want: "0.0"},
		{name: "float32", in: float32(0.25), want: "0.25"},
		{name: "float32 integral", in: float32(3), want: "3.0"},
		{name: "string plain", in: "hello", want: "'hello'"},
		{name: "string apostrophe", in: "It's", want: `'It\'s'`},
		{name: "string backslash", in: `a\b`, want: `'a\\b'`},
		{name: "string newline", in: "a\nb", want: `'a\nb'`},
		{name: "string tab", in: "a\tb", want: `'a\tb'`},
		{name: "empty list", in: []any{}, want: "[]"},
		{name: "empty map", in: map[string]any{}, want: "{}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Marshal(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}

func TestMarshalLists(t *testing.T) {
	got, err := Marshal([]any{1, "two", true, nil})
	require.NoError(t, err)
	assert.Equal(t, "[1, 'two', true, null]", string(got))
}

func TestMarshalMaps(t *testing.T) {
	got, err := Marshal(map[string]any{"b": 2, "a": 1})
	require.NoError(t, err)
	assert.Equal(t, "{ a: 1, b: 2 }", string(got))
}

func TestMarshalQuotedKey(t *testing.T) {
	got, err := Marshal(map[string]any{"has space": 1})
	require.NoError(t, err)
	assert.Equal(t, "{ 'has space': 1 }", string(got))
}

func TestMarshalMetaKeyStaysBare(t *testing.T) {
	got, err := Marshal(map[string]any{"@trigger": "x"})
	require.NoError(t, err)
	assert.Equal(t, "{ @trigger: 'x' }", string(got))
}

func TestMarshalNested(t *testing.T) {
	in := map[string]any{
		"a": []any{1, 2},
		"b": map[string]any{"c": "d"},
	}
	got, err := Marshal(in)
	require.NoError(t, err)
	assert.Equal(t, "{ a: [1, 2], b: { c: 'd' } }", string(got))
}

func TestMarshalPointer(t *testing.T) {
	n := 42
	got, err := Marshal(&n)
	require.NoError(t, err)
	assert.Equal(t, "42", string(got))

	var nilPtr *int
	got, err = Marshal(nilPtr)
	require.NoError(t, err)
	assert.Equal(t, "null", string(got))
}

func TestMarshalBytes(t *testing.T) {
	got, err := Marshal([]byte{0x01, 0x02, 0x03})
	require.NoError(t, err)
	assert.Equal(t, "'AQID'", string(got))
}

func TestMarshalStruct(t *testing.T) {
	type Foo struct {
		BarBaz string
		Count  int
	}
	got, err := Marshal(Foo{BarBaz: "hi", Count: 3})
	require.NoError(t, err)
	assert.Equal(t, "{ bar-baz: 'hi', count: 3 }", string(got))
}

func TestMarshalStructTags(t *testing.T) {
	type Foo struct {
		A string `ub:"alpha"`
		B string `ub:"beta,omitempty"`
		C string `ub:"-"`
		D string `ub:",omitempty"`
		E string
	}
	tests := []struct {
		name string
		in   Foo
		want string
	}{
		{
			name: "all populated",
			in:   Foo{A: "a", B: "b", C: "skip", D: "d", E: "e"},
			want: "{ alpha: 'a', beta: 'b', d: 'd', e: 'e' }",
		},
		{
			name: "omitempty drops zero",
			in:   Foo{A: "a", E: "e"},
			want: "{ alpha: 'a', e: 'e' }",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Marshal(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}

func TestMarshalUnexportedFieldsSkipped(t *testing.T) {
	type foo struct {
		Public  string
		private string
	}
	got, err := Marshal(foo{Public: "p", private: "s"})
	require.NoError(t, err)
	assert.Equal(t, "{ public: 'p' }", string(got))
}

func TestMarshalTime(t *testing.T) {
	when := time.Date(2026, 5, 20, 15, 4, 5, 0, time.UTC)
	got, err := Marshal(when)
	require.NoError(t, err)
	assert.Equal(t, "'2026-05-20T15:04:05Z'", string(got))
}

func TestMarshalDuration(t *testing.T) {
	tests := []struct {
		name string
		in   time.Duration
		want string
	}{
		{name: "zero", in: 0, want: "'0s'"},
		{name: "nanoseconds", in: 42 * time.Nanosecond, want: "'42ns'"},
		{name: "microseconds", in: 711785 * time.Nanosecond, want: "'711.785us'"},
		{name: "milliseconds", in: 1500 * time.Millisecond, want: "'1.5s'"},
		{name: "seconds", in: 30 * time.Second, want: "'30s'"},
		{name: "minutes-and-seconds", in: 90 * time.Second, want: "'1m30s'"},
		{name: "hours-and-seconds", in: time.Hour + 30*time.Second, want: "'1h0m30s'"},
		{name: "negative", in: -30 * time.Second, want: "'-30s'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Marshal(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}

type customMarshaler struct {
	tag string
}

func (c customMarshaler) MarshalUB() ([]byte, error) {
	return []byte("'custom:" + c.tag + "'"), nil
}

type erroringMarshaler struct{}

func (erroringMarshaler) MarshalUB() ([]byte, error) {
	return nil, errors.New("boom")
}

func TestMarshalerInterface(t *testing.T) {
	got, err := Marshal(customMarshaler{tag: "x"})
	require.NoError(t, err)
	assert.Equal(t, "'custom:x'", string(got))
}

func TestMarshalerError(t *testing.T) {
	_, err := Marshal(erroringMarshaler{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
}

func TestMarshalUnsupported(t *testing.T) {
	ch := make(chan int)
	_, err := Marshal(ch)
	require.Error(t, err)
}

func TestMarshalIndentAtom(t *testing.T) {
	got, err := MarshalIndent("hello", "", "  ")
	require.NoError(t, err)
	assert.Equal(t, "'hello'", string(got))
}

func TestMarshalIndentEmpty(t *testing.T) {
	got, err := MarshalIndent([]any{}, "", "  ")
	require.NoError(t, err)
	assert.Equal(t, "[]", string(got))

	got, err = MarshalIndent(map[string]any{}, "", "  ")
	require.NoError(t, err)
	assert.Equal(t, "{}", string(got))
}

func TestMarshalIndentList(t *testing.T) {
	got, err := MarshalIndent([]any{1, 2, 3}, "", "  ")
	require.NoError(t, err)
	want := "[\n  1,\n  2,\n  3,\n]"
	assert.Equal(t, want, string(got))
}

func TestMarshalIndentMap(t *testing.T) {
	got, err := MarshalIndent(map[string]any{"a": 1, "b": 2}, "", "  ")
	require.NoError(t, err)
	want := "{\n  a: 1\n  b: 2\n}"
	assert.Equal(t, want, string(got))
}

func TestMarshalIndentNested(t *testing.T) {
	in := map[string]any{
		"alpha": []any{1, 2},
		"beta":  map[string]any{"gamma": "delta"},
	}
	got, err := MarshalIndent(in, "", "  ")
	require.NoError(t, err)
	want := "{\n  alpha: [\n    1,\n    2,\n  ]\n  beta: {\n    gamma: 'delta'\n  }\n}"
	assert.Equal(t, want, string(got))
}

func TestMarshalIndentPrefix(t *testing.T) {
	got, err := MarshalIndent([]any{1, 2}, ">>", "  ")
	require.NoError(t, err)
	want := "[\n>>  1,\n>>  2,\n>>]"
	assert.Equal(t, want, string(got))
}

func TestMarshalRemainder(t *testing.T) {
	type Manifest struct {
		Kind  string         `ub:"kind,omitempty"`
		Extra map[string]any `ub:",remain"`
	}
	got, err := Marshal(Manifest{Extra: map[string]any{"data": int64(9007199254740993), "nil": nil}})
	require.NoError(t, err)
	assert.Equal(t, "{ data: 9007199254740993, nil: null }", string(got))
	_, err = Marshal(Manifest{Extra: map[string]any{"kind": "x"}})
	require.ErrorContains(t, err, "kind")
}

func TestInvalidRemainder(t *testing.T) {
	tests := []any{
		struct {
			Extra *map[string]any `ub:",remain"`
		}{},
		struct {
			Extra map[int]any `ub:",remain"`
		}{},
		struct {
			Extra map[string]error `ub:",remain"`
		}{},
		struct {
			Extra []any `ub:",remain"`
		}{},
		struct {
			extra map[string]any `ub:",remain"`
		}{},
		struct {
			Extra map[string]any `ub:"-,remain"`
		}{},
		struct {
			Extra map[string]any `ub:",remain,squash"`
		}{},
		struct {
			Extra map[string]string `ub:",remain"`
		}{},
		struct {
			Extra map[string]any `ub:"extra,remain"`
		}{},
		struct {
			Extra map[string]any `ub:",remain,remain"`
		}{},
		struct {
			Extra map[string]any `ub:",remain,omitempty"`
		}{},
		struct {
			Extra map[string]any `ub:",remain"`
			Other map[string]any `ub:",remain"`
		}{},
	}
	for _, value := range tests {
		_, err := Marshal(value)
		require.Error(t, err)
	}
}

func TestRemainderValues(t *testing.T) {
	type Key string
	type Value any
	type Extras map[Key]Value
	type Child struct {
		Name  string `ub:"name"`
		Extra Extras `ub:",remain"`
	}
	type Parent struct {
		Children []*Child `ub:"children"`
	}
	input := Parent{Children: []*Child{{Name: "n", Extra: Extras{
		"null": nil, "large": int64(9007199254740993), "zero": math.Copysign(0, -1),
		"nested": map[string]any{"x": true},
	}}}}
	for _, pretty := range []bool{false, true} {
		var data []byte
		var err error
		if pretty {
			data, err = MarshalIndent(input, "", "  ")
		} else {
			data, err = Marshal(input)
		}
		require.NoError(t, err)
		var result Parent
		require.NoError(t, Unmarshal(data, &result))
		assert.Equal(t, input, result)
		assert.True(t, math.Signbit(result.Children[0].Extra["zero"].(float64)))
		assert.NotContains(t, string(data), "extra:")
	}
	assert.Equal(t, int64(9007199254740993), input.Children[0].Extra["large"])
	data, err := Marshal(Child{Name: "empty"})
	require.NoError(t, err)
	require.NoError(t, Unmarshal(data, input.Children[0]))
	assert.Nil(t, input.Children[0].Extra)
}

func TestMarshalRemainderCollisionPath(t *testing.T) {
	type Manifest struct {
		Kind  string         `ub:"kind"`
		Extra map[string]any `ub:",remain"`
	}
	type Container struct {
		Body Manifest `ub:"body"`
	}
	_, err := Marshal(Container{Body: Manifest{Extra: map[string]any{"kind": "collision"}}})
	require.ErrorContains(t, err, "body")
	require.ErrorContains(t, err, "kind")
}

func TestMarshalFiniteFloatsAtIntegerLimits(t *testing.T) {
	inside := math.Nextafter(0x1p63, 0)
	wide := []float64{
		math.Copysign(0, -1), inside, -inside, 0x1p63, -0x1p63, 1e20, -1e20,
		math.MaxFloat64, -math.MaxFloat64,
	}
	narrow := []float32{
		1.25, math.Nextafter32(0x1p63, 0), 0x1p63, -0x1p63,
		math.MaxFloat32, -math.MaxFloat32,
	}
	data, err := MarshalIndent([]any{wide, narrow}, "", "  ")
	require.NoError(t, err)
	want := ubtest.ReadFixture(t, "testdata/finite-floats.txt")
	assert.Equal(t, want, string(data)+"\n")

	for _, value := range wide {
		encoded, err := Marshal(value)
		require.NoError(t, err)
		var decoded float64
		if assert.NoError(t, Unmarshal(encoded, &decoded)) {
			assert.Equal(t, math.Float64bits(value), math.Float64bits(decoded))
		}
	}
	for _, value := range narrow {
		encoded, err := Marshal(value)
		require.NoError(t, err)
		var decoded float32
		if assert.NoError(t, Unmarshal(encoded, &decoded)) {
			assert.Equal(t, math.Float32bits(value), math.Float32bits(decoded))
		}
	}
}

func TestMarshalFloatsAndLargeUint64(t *testing.T) {
	for _, want := range []float64{1e6, 1e-5, -1e6, -1e-5} {
		data, err := Marshal(want)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "e")
		assert.NotContains(t, string(data), "E")
		var got float64
		require.NoError(t, Unmarshal(data, &got))
		assert.Equal(t, want, got)
	}

	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		_, err := Marshal(bad)
		require.Error(t, err)
	}

	_, err := Marshal(uint64(math.MaxInt64) + 1)
	require.Error(t, err)

	data, err := Marshal(uint64(math.MaxInt64))
	require.NoError(t, err)
	var gotUint uint64
	require.NoError(t, Unmarshal(data, &gotUint))
	assert.Equal(t, uint64(math.MaxInt64), gotUint)
}

func TestMarshalEscapesNulByte(t *testing.T) {
	in := map[string]string{"k\x00ey": "a\x00b"}
	data, err := Marshal(in)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "\x00")
	assert.Contains(t, string(data), `\0`)
	var got map[string]string
	require.NoError(t, Unmarshal(data, &got))
	assert.Equal(t, in, got)
}

func TestValidateObjectsRejectsDuplicateTagsWithoutRemain(t *testing.T) {
	type Dup struct {
		First  string `ub:"same"`
		Second string `ub:"same"`
	}
	_, err := Marshal(Dup{First: "a", Second: "b"})
	require.ErrorContains(t, err, "ambiguous declared name")

	var out Dup
	err = Unmarshal([]byte("{ same: 'a' }"), &out)
	require.ErrorContains(t, err, "ambiguous declared name")
}

type ptrMarshaler struct{ Val string }

func (p *ptrMarshaler) MarshalUB() ([]byte, error) {
	return []byte("'ptr:" + p.Val + "'"), nil
}

func TestMarshalAddressablePointerReceiverMarshaler(t *testing.T) {
	type Holder struct {
		Item ptrMarshaler
	}
	h := Holder{Item: ptrMarshaler{Val: "ok"}}
	got, err := Marshal(&h)
	require.NoError(t, err)
	assert.Equal(t, "{ item: 'ptr:ok' }", string(got))
}
