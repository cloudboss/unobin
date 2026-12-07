package stateref

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseStateRefAndString(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantSegs []StateAddressSegment
	}{
		{
			name:  "simple resource",
			input: "resource.web",
			wantSegs: []StateAddressSegment{
				{Category: CategoryResource, Name: "web"},
			},
		},
		{
			name:  "nested data source and action",
			input: "resource.app/data-source.cfg/action.deploy",
			wantSegs: []StateAddressSegment{
				{Category: CategoryResource, Name: "app"},
				{Category: CategoryDataSource, Name: "cfg"},
				{Category: CategoryAction, Name: "deploy"},
			},
		},
		{
			name:  "key with slash and at sign",
			input: "resource.app['us/east@1']/resource.item['a/b']",
			wantSegs: []StateAddressSegment{
				{Category: CategoryResource, Name: "app", Key: &StringKey{Value: "us/east@1"}},
				{Category: CategoryResource, Name: "item", Key: &StringKey{Value: "a/b"}},
			},
		},
		{
			name:  "key starting with closing bracket and slash",
			input: "resource.app[']a/b']/resource.leaf",
			wantSegs: []StateAddressSegment{
				{Category: CategoryResource, Name: "app", Key: &StringKey{Value: "]a/b"}},
				{Category: CategoryResource, Name: "leaf"},
			},
		},
		{
			name:  "key starting with closing bracket and at sign",
			input: "resource.app[']@']",
			wantSegs: []StateAddressSegment{
				{Category: CategoryResource, Name: "app", Key: &StringKey{Value: "]@"}},
			},
		},
		{
			name:  "empty instance key",
			input: "resource.app['']",
			wantSegs: []StateAddressSegment{
				{Category: CategoryResource, Name: "app", Key: &StringKey{Value: ""}},
			},
		},
		{
			name:  "escaped quotes backslashes and newlines",
			input: `resource.app['a\'b\\c\nd\re\tf']`,
			wantSegs: []StateAddressSegment{
				{
					Category: CategoryResource,
					Name:     "app",
					Key:      &StringKey{Value: "a'b\\c\nd\re\tf"},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref, err := ParseStateRef(tt.input)
			require.NoError(t, err)
			require.Equal(t, tt.wantSegs, ref.Segments)
			require.Equal(t, tt.input, ref.String())

			entry, err := Parse(tt.input)
			require.NoError(t, err)
			require.Equal(t, tt.input, entry.String())
			require.NoError(t, ValidateAddress(tt.input))
		})
	}
}

func TestParseStateRefErrors(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "at outside key", input: "std.file@resource.web"},
		{name: "empty leading segment", input: "/resource.web"},
		{name: "empty trailing segment", input: "resource.web/"},
		{name: "empty middle segment", input: "resource.app//resource.web"},
		{name: "missing dot", input: "resource"},
		{name: "unknown category", input: "module.web"},
		{name: "field access", input: "resource.web.id"},
		{name: "field access after key", input: "resource.web['a'].id"},
		{name: "invalid ident start", input: "resource.1web"},
		{name: "invalid ident end", input: "resource.web-"},
		{name: "unquoted key", input: "resource.web[a]"},
		{name: "unterminated key", input: "resource.web['a"},
		{name: "trailing backslash in key", input: `resource.web['a\`},
		{name: "raw newline in key", input: "resource.web['a\nb']"},
		{name: "raw cr in key", input: "resource.web['a\rb']"},
		{name: "trailing chars after key", input: "resource.web['a']extra"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseStateRef(tt.input)
			require.Error(t, err)
			require.Error(t, ValidateAddress(tt.input))
		})
	}
}

func TestAppendSplitParentAndSame(t *testing.T) {
	keys := []string{
		"simple",
		"",
		"]a/b",
		"]@",
		"line1\nline2\r\t'\\",
	}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			addr, err := AppendInstanceKey("resource.app/resource.item", key)
			require.NoError(t, err)

			tmpl, gotKey, ok, err := SplitInstanceKey(addr)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, "resource.app/resource.item", tmpl)
			require.Equal(t, key, gotKey)

			parent, err := Parent(addr)
			require.NoError(t, err)
			require.Equal(t, "resource.app", parent)
		})
	}

	_, err := AppendInstanceKey("resource.item['a']", "b")
	require.Error(t, err)

	tmpl, key, ok, err := SplitInstanceKey("resource.item")
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, "resource.item", tmpl)
	require.Empty(t, key)

	parent, err := Parent("resource.item")
	require.NoError(t, err)
	require.Empty(t, parent)

	a, err := Parse("resource.web")
	require.NoError(t, err)
	b, err := Parse("resource.web")
	require.NoError(t, err)
	c, err := Parse("resource.api")
	require.NoError(t, err)
	require.True(t, Same(a, b))
	require.False(t, Same(a, c))
}
