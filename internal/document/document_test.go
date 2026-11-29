package document

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecodeJSON(t *testing.T) {
	for _, tt := range []struct {
		text string
		want any
	}{
		{`{"id":9007199254740993,"items":[true,null,"web"]}`, map[string]any{
			"id": int64(9007199254740993), "items": []any{true, nil, "web"},
		}},
		{`-9223372036854775808`, int64(math.MinInt64)},
		{`9223372036854775807`, int64(math.MaxInt64)},
		{`[{},[]]`, []any{map[string]any{}, []any{}}},
		{`null`, nil}, {`"web"`, "web"}, {`false`, false},
		{`1.5`, 1.5}, {`1e3`, float64(1000)},
	} {
		t.Run(tt.text, func(t *testing.T) {
			got, err := DecodeJSON(tt.text)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
	value, err := DecodeJSON(`-0`)
	require.NoError(t, err)
	require.True(t, math.Signbit(value.(float64)))
}

func TestDecodeJSONRejectsInvalidDocuments(t *testing.T) {
	for _, text := range []string{
		"", " \n", `{`, `{} {}`, `{"a":1,"a":2}`, `{"a":1,"\u0061":2}`,
		`[9223372036854775808]`, `-9223372036854775809`, `1e400`, `1e-4000`,
		"\"\xff\"", strings.Repeat("[", 258) + strings.Repeat("]", 258),
	} {
		t.Run(text, func(t *testing.T) {
			_, err := DecodeJSON(text)
			require.Error(t, err)
		})
	}
}

func TestDecodeYAML(t *testing.T) {
	for _, tt := range []struct {
		name string
		text string
		want any
	}{
		{"manifest", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: web\n", map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "web"},
		}},
		{"core scalars", "[yes, no, on, 2026-11-29, true, FALSE, null, ~, 0123, 0o17, 0xFF]",
			[]any{"yes", "no", "on", "2026-11-29", true, false, nil, nil,
				int64(123), int64(15), int64(255)}},
		{"large integer", "id: 9007199254740993", map[string]any{"id": int64(9007199254740993)}},
		{"quoted scalars", "['null', '123', 'true', '']", []any{"null", "123", "true", ""}},
		{"tags", "[!!str 123, !!int '123', !!float 3, !!bool 'true', !!null null]",
			[]any{"123", int64(123), float64(3), true, nil}},
		{"alias", "first: &value {name: web}\nsecond: *value", map[string]any{
			"first": map[string]any{"name": "web"}, "second": map[string]any{"name": "web"},
		}},
		{"merge key", "<<: {name: web}", map[string]any{"<<": map[string]any{"name": "web"}}},
		{"null", "null", nil}, {"empty document", "---\n", nil},
		{"empty member", "name:\n", map[string]any{"name": nil}},
		{"empty containers", "[{}, []]", []any{map[string]any{}, []any{}}},
		{"floats", "[.5, 3., 1e3]", []any{0.5, float64(3), float64(1000)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeYAML(tt.text)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
	value, err := DecodeYAML("-0.0")
	require.NoError(t, err)
	require.True(t, math.Signbit(value.(float64)))
	value, err = DecodeYAML("first: &value {name: web}\nsecond: *value")
	require.NoError(t, err)
	obj := value.(map[string]any)
	obj["first"].(map[string]any)["name"] = "changed"
	require.Equal(t, "web", obj["second"].(map[string]any)["name"])
}

func TestDecodeYAMLRejectsInvalidDocuments(t *testing.T) {
	for _, text := range []string{
		"", " \n", "# comment\n", "[", "name: web\n---\nname: worker",
		"name: web\nname: worker", "name: web\n'name': worker", "1: web", "true: web",
		"? [one, two]\n: web", "!custom web", "!!timestamp 2026-11-29", "!!binary aGk=",
		"!!str [one]", "!!int no", "!!bool yes", "!!null no", "!!merge '<<'",
		".inf", ".nan", "9223372036854775808", "1e400", "1e-4000",
		"&value [*value]", "*missing", "\xff", "key: secret\n  invalid: [",
	} {
		t.Run(text, func(t *testing.T) {
			_, err := DecodeYAML(text)
			require.Error(t, err)
		})
	}
}

func TestDecodeYAMLAll(t *testing.T) {
	for _, text := range []string{"", " \n", "# comment\n"} {
		got, err := DecodeYAMLAll(text)
		require.NoError(t, err)
		require.Equal(t, []any{}, got)
	}
	single, err := DecodeYAMLAll("name: web")
	require.NoError(t, err)
	require.Equal(t, []any{map[string]any{"name": "web"}}, single)
	got, err := DecodeYAMLAll("name: web\n---\n---\nname: worker\n")
	require.NoError(t, err)
	require.Equal(t, []any{map[string]any{"name": "web"}, nil,
		map[string]any{"name": "worker"}}, got)
	for _, text := range []string{
		"name: web\n---\n[", "name: web\n---\nname: x\nname: y",
		"&item {name: web}\n---\n*item",
	} {
		got, err := DecodeYAMLAll(text)
		require.Error(t, err)
		require.Nil(t, got)
	}
}

func TestYAMLLimits(t *testing.T) {
	for _, text := range []string{
		strings.Repeat("[", 258) + strings.Repeat("]", 258),
		"[" + strings.Repeat("null,", 100001) + "]",
		"a: &a [1,1,1,1,1,1,1,1,1,1]\nb: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a,*a]\n" +
			"c: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b,*b]\n" +
			"d: &d [*c,*c,*c,*c,*c,*c,*c,*c,*c,*c]\ne: [*d,*d,*d,*d,*d,*d,*d,*d,*d,*d]",
	} {
		_, err := DecodeYAML(text)
		require.Error(t, err)
	}
}

func TestEncodeYAML(t *testing.T) {
	got, err := EncodeYAML(map[string]any{
		"b": []any{int64(1), "true"}, "a": map[string]any{"z": nil, "a": true},
	})
	require.NoError(t, err)
	require.Equal(t, "a:\n  a: true\n  z: null\nb:\n  - 1\n  - \"true\"\n", got)
	for _, value := range []any{
		nil, true, int64(math.MaxInt64), 1.5, math.Copysign(0, -1), "true", "123",
		"2026-11-29", "text\n", "", map[string]any{}, []any{},
	} {
		text, err := EncodeYAML(value)
		require.NoError(t, err)
		parsed, err := DecodeYAML(text)
		require.NoError(t, err)
		require.Equal(t, value, parsed)
		if n, ok := value.(float64); ok && n == 0 {
			require.True(t, math.Signbit(parsed.(float64)))
		}
	}
}

func TestEncodeYAMLRejectsUnsupportedValues(t *testing.T) {
	cycle := map[string]any{}
	cycle["self"] = cycle
	for _, value := range []any{
		[]byte("hello"), map[string]any{"bytes": []byte("hello")},
		math.NaN(), []any{math.Inf(1)}, cycle, "\xff",
	} {
		_, err := EncodeYAML(value)
		require.Error(t, err)
	}
}
