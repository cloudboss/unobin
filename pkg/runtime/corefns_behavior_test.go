package runtime

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func evalCore(t *testing.T, src string, inputs map[string]any) (any, error) {
	t.Helper()
	f, err := lang.ParseSource("", []byte("v: "+src+"\n"))
	require.NoError(t, err)
	require.Len(t, f.Body.Fields, 1)
	return Eval(f.Body.Fields[0].Value, &EvalContext{Inputs: inputs})
}

func TestFunctionB64Encode(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{"string", "@core.b64-encode('hello')", "aGVsbG8="},
		{"bytes", "@core.b64-encode([0, 127, 255])", "AH//"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := evalCore(t, tt.src, nil)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}

	got, err := fnB64Encode([]byte{0, 127, 255})
	require.NoError(t, err)
	require.Equal(t, "AH//", got)
}

func TestFunctionB64Decode(t *testing.T) {
	got, err := evalCore(t, "@core.b64-decode('aGVsbG8=')", nil)
	require.NoError(t, err)
	require.Equal(t, "hello", got)
}

func TestFunctionB64Roundtrip(t *testing.T) {
	got, err := evalCore(t, "@core.b64-decode(@core.b64-encode('plain text'))", nil)
	require.NoError(t, err)
	require.Equal(t, "plain text", got)
}

func TestFunctionB64DecodeBad(t *testing.T) {
	_, err := evalCore(t, "@core.b64-decode('not-base64!!')", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "b64-decode")
}

func TestFunctionB64EncodeWrongType(t *testing.T) {
	_, err := evalCore(t, "@core.b64-encode(1)", nil)
	require.EqualError(t, err,
		"b64-encode: argument must be a string or bytes, got an integer")

	_, err = evalCore(t, "@core.b64-encode([256])", nil)
	require.EqualError(t, err, "b64-encode: element 0 must be a byte, got 256")

	_, err = evalCore(t, "@core.b64-encode(['x'])", nil)
	require.EqualError(t, err,
		"b64-encode: element 0 must be a byte, got a string")
}

func TestFunctionRange(t *testing.T) {
	got, err := evalCore(t, "@core.range(3)", nil)
	require.NoError(t, err)
	require.Equal(t, []any{int64(0), int64(1), int64(2)}, got)

	got, err = evalCore(t, "@core.range(0)", nil)
	require.NoError(t, err)
	require.Equal(t, []any{}, got)
}

func TestFunctionRangeNegative(t *testing.T) {
	_, err := evalCore(t, "@core.range(-1)", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "non-negative")
}

func TestFunctionRangeNonInt(t *testing.T) {
	_, err := evalCore(t, "@core.range(1.5)", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "integer")
}

func TestFunctionLength(t *testing.T) {
	cases := []struct {
		src  string
		want int64
	}{
		{"@core.length('hello')", 5},
		{"@core.length('')", 0},
		{"@core.length([1, 2, 3])", 3},
		{"@core.length([])", 0},
		{"@core.length({ a: 1, b: 2 })", 2},
		{"@core.length({})", 0},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, nil)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestFunctionLengthTypeError(t *testing.T) {
	_, err := evalCore(t, "@core.length(1)", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "string, list, or map")
}

func TestFunctionLengthCountsRunes(t *testing.T) {
	// Characters that take more than one byte each: length counts
	// characters, not bytes.
	cases := []struct {
		src  string
		want int64
	}{
		{"@core.length('café')", 4},
		{"@core.length('日本語')", 3},
		{"@core.length('😀')", 1},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, nil)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestFunctionNested(t *testing.T) {
	got, err := evalCore(t, "@core.join(['x', @core.b64-encode('plain')], '-')", nil)
	require.NoError(t, err)
	require.Equal(t, "x-cGxhaW4=", got)
}

func TestFunctionJoin(t *testing.T) {
	inputs := map[string]any{
		"hosts": []any{"web-1", "web-2", "web-3"},
		"ports": []any{int64(80), int64(443)},
	}
	cases := []struct{ src, want string }{
		{"@core.join(['a', 'b', 'c'], ', ')", "a, b, c"},
		{"@core.join(['only'], ', ')", "only"},
		{"@core.join([], ', ')", ""},
		{"@core.join(['a', 'b'], '')", "ab"},
		{"@core.join(['a', 'b'], ' -> ')", "a -> b"},
		{"@core.join([1, 2, 3], '-')", "1-2-3"},
		{"@core.join([true, false], ' ')", "true false"},
		{"@core.join([1.5, 2.0], ',')", "1.5,2"},
		{"@core.join(['a', 1, true], ' ')", "a 1 true"},
		{"@core.join(input.hosts, ', ')", "web-1, web-2, web-3"},
		{"@core.join(input.ports, ':')", "80:443"},
		{"@core.join(@core.range(3), '+')", "0+1+2"},
		{"@core.join([for h in input.hosts: h when h != 'web-2'], '/')", "web-1/web-3"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, inputs)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

// TestFunctionJoinMatchesSlotRendering proves a joined element and an
// interpolation slot turn the same scalar into the same text.
func TestFunctionJoinMatchesSlotRendering(t *testing.T) {
	scalars := []any{"text", true, false, int64(42), 1.25, 2.0}
	for _, v := range scalars {
		inputs := map[string]any{"x": v}
		joined, err := evalCore(t, "@core.join([input.x], '')", inputs)
		require.NoError(t, err)
		slotted, err := evalCore(t, "$'{{ input.x }}'", inputs)
		require.NoError(t, err)
		require.Equal(t, slotted, joined)
	}
}

func TestFunctionJoinNullElement(t *testing.T) {
	_, err := evalCore(t, "@core.join(['a', null, 'c'], ',')", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "join: element 1 is null")
}

func TestFunctionJoinCompositeElement(t *testing.T) {
	inputs := map[string]any{"xs": []any{"a", []any{"b"}}}
	_, err := evalCore(t, "@core.join(input.xs, ',')", inputs)
	require.Error(t, err)
	require.Contains(t, err.Error(), "join: element 1 must be a scalar, got a list")
}

func TestFunctionJoinNonListFirst(t *testing.T) {
	_, err := evalCore(t, "@core.join('a', ',')", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "join: argument 1 must be a list, got a string")
}

func TestFunctionJoinNonStringSeparator(t *testing.T) {
	_, err := evalCore(t, "@core.join(['a'], 1)", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "join: argument 2 must be a string, got an integer")
}

func TestFunctionToJSON(t *testing.T) {
	inputs := map[string]any{"missing": nil}
	cases := []struct{ src, want string }{
		{"@core.to-json('hi')", `"hi"`},
		{`@core.to-json('with \'quote\'')`, `"with 'quote'"`},
		{`@core.to-json('a\nb')`, `"a\nb"`},
		{"@core.to-json('a<b>&c')", `"a<b>&c"`},
		{"@core.to-json(1)", "1"},
		{"@core.to-json(1.5)", "1.5"},
		{"@core.to-json(true)", "true"},
		{"@core.to-json(null)", "null"},
		{"@core.to-json(input.missing)", "null"},
		{"@core.to-json([])", "[]"},
		{"@core.to-json(['a', 'b'])", `["a","b"]`},
		{"@core.to-json([1, [2, 3]])", "[1,[2,3]]"},
		{"@core.to-json({})", "{}"},
		{"@core.to-json({ b: 2, a: 1 })", `{"a":1,"b":2}`},
		{"@core.to-json({ a: [1, 2], b: { c: true } })", `{"a":[1,2],"b":{"c":true}}`},
		{"@core.to-json({ note: null })", `{"note":null}`},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, inputs)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

// TestFunctionToJSONDeterministic proves object keys come out sorted,
// so repeated rendering of the same value is byte-identical.
func TestFunctionToJSONDeterministic(t *testing.T) {
	src := "@core.to-json({ e: 5, a: 1, d: { z: 26, m: 13 }, c: [3], b: 2 })"
	want := `{"a":1,"b":2,"c":[3],"d":{"m":13,"z":26},"e":5}`
	for range 20 {
		got, err := evalCore(t, src, nil)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}

func TestFunctionAll(t *testing.T) {
	cases := []struct {
		src  string
		want any
	}{
		{"@core.all([true, true])", true},
		{"@core.all([true, false])", false},
		{"@core.all([])", true},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, nil)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestFunctionAny(t *testing.T) {
	cases := []struct {
		src  string
		want any
	}{
		{"@core.any([false, true])", true},
		{"@core.any([false, false])", false},
		{"@core.any([])", false},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, nil)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestFunctionAllOverComprehension(t *testing.T) {
	inputs := map[string]any{"replicas": []any{
		map[string]any{"port": int64(443)},
		map[string]any{"port": int64(8080)},
	}}
	got, err := evalCore(t, "@core.all([for r in input.replicas: r.port > 0])", inputs)
	require.NoError(t, err)
	require.Equal(t, true, got)

	inputs["replicas"] = []any{map[string]any{"port": int64(0)}}
	got, err = evalCore(t, "@core.all([for r in input.replicas: r.port > 0])", inputs)
	require.NoError(t, err)
	require.Equal(t, false, got)
}

func TestFunctionAllNonBooleanElement(t *testing.T) {
	_, err := evalCore(t, "@core.all([true, 1])", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "all: argument 1: element 1 must be a boolean, got an integer")
}

func TestFunctionAnyNonList(t *testing.T) {
	_, err := evalCore(t, "@core.any('x')", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "any: argument 1 must be a list, got a string")
}

func TestFunctionMerge(t *testing.T) {
	cases := []struct {
		src  string
		want map[string]any
	}{
		{"@core.merge()", map[string]any{}},
		{"@core.merge({ a: 1 })", map[string]any{"a": int64(1)}},
		{"@core.merge({ a: 1 }, { b: 2 })", map[string]any{"a": int64(1), "b": int64(2)}},
		{"@core.merge({ a: 1 }, { a: 2 })", map[string]any{"a": int64(2)}},
		{
			"@core.merge({ a: 1, b: 2 }, { b: 3 }, { a: 4 })",
			map[string]any{"a": int64(4), "b": int64(3)},
		},
		{"@core.merge({ a: [1, 2] }, { a: [3] })", map[string]any{"a": []any{int64(3)}}},
		{
			"@core.merge({ a: { x: 1, y: 2 } }, { a: { z: 3 } })",
			map[string]any{"a": map[string]any{"z": int64(3)}},
		},
		{"@core.merge(null, { a: 1 })", map[string]any{"a": int64(1)}},
		{"@core.merge({ a: 1 }, null)", map[string]any{"a": int64(1)}},
		{"@core.merge({ a: null })", map[string]any{"a": nil}},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, nil)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestFunctionMergeNonObjectArgument(t *testing.T) {
	_, err := evalCore(t, "@core.merge({ a: 1 }, 'x')", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "merge: argument 2 must be an object, got a string")
}

// TestFunctionMergeResultIsFresh proves the merged object is a new
// container: writing to it must not reach the arguments.
func TestFunctionMergeResultIsFresh(t *testing.T) {
	base := map[string]any{"a": int64(1)}
	overlay := map[string]any{"b": int64(2)}
	out, err := fnMerge(base, overlay)
	require.NoError(t, err)
	out["a"] = int64(99)
	out["c"] = int64(3)
	require.Equal(t, map[string]any{"a": int64(1)}, base)
	require.Equal(t, map[string]any{"b": int64(2)}, overlay)
}

func TestFunctionToInteger(t *testing.T) {
	cases := []struct {
		src  string
		want int64
	}{
		{"@core.to-integer(5)", 5},
		{"@core.to-integer(2.9)", 2},
		{"@core.to-integer(-2.9)", -2},
		{"@core.to-integer(2.0)", 2},
		{"@core.to-integer('42')", 42},
		{"@core.to-integer('-7')", -7},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, nil)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestFunctionToIntegerErrors(t *testing.T) {
	cases := []struct{ src, msg string }{
		{"@core.to-integer('abc')", `to-integer: "abc" is not an integer`},
		{"@core.to-integer('2.5')", `to-integer: "2.5" is not an integer`},
		{"@core.to-integer(true)", "to-integer: argument must be a string or number, got a boolean"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			_, err := evalCore(t, c.src, nil)
			require.Error(t, err)
			require.Contains(t, err.Error(), c.msg)
		})
	}
}

func TestFunctionToNumber(t *testing.T) {
	cases := []struct {
		src  string
		want float64
	}{
		{"@core.to-number(5)", 5.0},
		{"@core.to-number(1.5)", 1.5},
		{"@core.to-number('3.14')", 3.14},
		{"@core.to-number('42')", 42.0},
		{"@core.to-number('-0.5')", -0.5},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, nil)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestFunctionToNumberErrors(t *testing.T) {
	cases := []struct{ src, msg string }{
		{"@core.to-number('abc')", `to-number: "abc" is not a number`},
		{"@core.to-number(true)", "to-number: argument must be a string or number, got a boolean"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			_, err := evalCore(t, c.src, nil)
			require.Error(t, err)
			require.Contains(t, err.Error(), c.msg)
		})
	}
}

func TestFunctionToString(t *testing.T) {
	cases := []struct {
		src  string
		want string
	}{
		{"@core.to-string('hi')", "hi"},
		{"@core.to-string(42)", "42"},
		{"@core.to-string(1.5)", "1.5"},
		{"@core.to-string(2.0)", "2"},
		{"@core.to-string(true)", "true"},
		{"@core.to-string(false)", "false"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, nil)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestFunctionToStringErrors(t *testing.T) {
	cases := []struct{ src, msg string }{
		{"@core.to-string([1])", "to-string: argument must be a string, number, or boolean, got a list"},
		{
			"@core.to-string({ a: 1 })",
			"to-string: argument must be a string, number, or boolean, got an object",
		},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			_, err := evalCore(t, c.src, nil)
			require.Error(t, err)
			require.Contains(t, err.Error(), c.msg)
		})
	}
}

func TestFunctionToBoolean(t *testing.T) {
	cases := []struct {
		src  string
		want bool
	}{
		{"@core.to-boolean('true')", true},
		{"@core.to-boolean('false')", false},
		{"@core.to-boolean(true)", true},
		{"@core.to-boolean(false)", false},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			got, err := evalCore(t, c.src, nil)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}
}

func TestFunctionToBooleanErrors(t *testing.T) {
	cases := []struct{ src, msg string }{
		{"@core.to-boolean('yes')", `to-boolean: "yes" is not true or false`},
		{"@core.to-boolean('True')", `to-boolean: "True" is not true or false`},
		{"@core.to-boolean(1)", "to-boolean: argument must be a string or boolean, got an integer"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			_, err := evalCore(t, c.src, nil)
			require.Error(t, err)
			require.Contains(t, err.Error(), c.msg)
		})
	}
}

func TestCoreDocumentConversions(t *testing.T) {
	source := ubtest.ReadValidFixture(t, "testdata/ub/core-documents", "conversions")
	file, err := lang.ParseSource("conversions.ub", []byte(source))
	require.NoError(t, err)
	wants := map[string]any{
		"json":      map[string]any{"id": int64(9007199254740993), "name": "web"},
		"yaml":      map[string]any{"kind": "ConfigMap", "metadata": map[string]any{"name": "web"}},
		"all":       []any{map[string]any{"name": "web"}, map[string]any{"name": "worker"}},
		"yaml-text": "a: 1\nb: true\n",
		"json-text": `{"name":"web"}`,
		"mapped":    []any{`{"name":"web"}`, `{"name":"worker"}`},
	}
	scope := &typecheck.Scope{LookupFunction: func(library, name string) (typecheck.FuncSig, bool) {
		sig, ok := CoreFunctionSigs()[name]
		return sig, ok && library == lang.CoreNamespace
	}}
	for _, field := range file.Body.Fields {
		t.Run(field.Key.Name, func(t *testing.T) {
			errs := lang.NewErrorList(0)
			typecheck.Infer(field.Value, typecheck.TUnknown(), scope, errs)
			require.Empty(t, errs.Messages())
			got, err := Eval(field.Value, &EvalContext{})
			require.NoError(t, err)
			want, ok := wants[field.Key.Name]
			require.True(t, ok)
			require.Equal(t, want, got)
		})
	}
}

func TestCoreDocumentTypeErrors(t *testing.T) {
	root := "testdata/ub/core-document-types"
	ubtest.RequireInvalidFixtureGoldens(t, root)
	ubtest.Run(t, root, func(name string, source []byte) (string, []string) {
		file, err := lang.ParseSource(name, source)
		require.NoError(t, err)
		scope := &typecheck.Scope{LookupFunction: func(library, name string) (typecheck.FuncSig, bool) {
			sig, ok := CoreFunctionSigs()[name]
			return sig, ok && library == lang.CoreNamespace
		}}
		errs := lang.NewErrorList(0)
		for _, field := range file.Body.Fields {
			typecheck.Infer(field.Value, typecheck.TUnknown(), scope, errs)
		}
		return "", errs.Messages()
	}, ubtest.Substring())
}

func TestCoreDocumentErrors(t *testing.T) {
	for _, name := range []string{"from-json", "from-yaml", "from-yaml-all"} {
		t.Run(name, func(t *testing.T) {
			_, err := coreFunctions[name].Func([]any{"["})
			require.ErrorContains(t, err, name)
			_, err = coreFunctions[name].Func([]any{nil})
			require.Error(t, err)
		})
	}
	_, err := coreFunctions["to-yaml"].Func([]any{map[string]any{"bytes": []byte("secret")}})
	require.ErrorContains(t, err, "to-yaml")
	for _, name := range []string{"from-json", "from-yaml", "from-yaml-all"} {
		_, err := coreFunctions[name].Func([]any{"secret: [\n  invalid: 'secret-value'"})
		require.Error(t, err)
		require.NotContains(t, err.Error(), "secret")
	}
}

func TestCoreDocumentPending(t *testing.T) {
	source := ubtest.ReadValidFixture(t, "testdata/ub/core-documents", "pending")
	file, err := lang.ParseSource("pending.ub", []byte(source))
	require.NoError(t, err)
	for _, field := range file.Body.Fields {
		value, err := evaluate(field.Value, &EvalContext{Inputs: map[string]any{
			"text": PendingValue{Refs: []string{"data-source.manifest"}},
		}})
		require.NoError(t, err)
		require.True(t, value.isPending())
		got, err := value.display()
		require.NoError(t, err)
		pending, ok := got.(PendingValue)
		require.True(t, ok)
		require.Equal(t, []string{"data-source.manifest"}, pending.Refs)
	}
}
