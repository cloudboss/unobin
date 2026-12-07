package graphprint

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/runtime"
)

func TestParseFormatAndMachine(t *testing.T) {
	tests := []struct {
		input   string
		want    Format
		machine bool
		wantErr bool
	}{
		{input: "text", want: FormatText, machine: false},
		{input: "dot", want: FormatDOT, machine: false},
		{input: "json", want: FormatJSON, machine: true},
		{input: "unobin", want: FormatUnobin, machine: true},
		{input: "yaml", wantErr: true},
		{input: "", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := ParseFormat(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.machine, got.Machine())
		})
	}
}

func TestBuildDocumentNilDAG(t *testing.T) {
	doc := BuildDocument(nil, "empty", nil)
	assert.Equal(t, "graph", doc.Kind)
	assert.Equal(t, 1, doc.FormatVersion)
	assert.Equal(t, "empty", doc.Name)
	assert.NotNil(t, doc.Nodes)
	assert.Empty(t, doc.Nodes)
	assert.NotNil(t, doc.Edges)
	assert.Empty(t, doc.Edges)
	assert.NotNil(t, doc.Diagnostics)
	assert.Empty(t, doc.Diagnostics)
}

func TestBuildDocumentDeduplicatesEdgesAndBuildsBindings(t *testing.T) {
	dag := &runtime.DAG{
		Nodes: map[string]*runtime.Node{
			"resource.b": {
				Address:     "resource.b",
				Kind:        runtime.NodeResource,
				LibraryPath: "example.com/lib",
				Alias:       "lib",
				Type:        "item",
			},
			"data-source.a": {
				Address: "data-source.a",
				Kind:    runtime.NodeDataSource,
				Alias:   "lib",
				Type:    "lookup",
			},
			"output.out": {
				Address: "output.out",
				Kind:    runtime.NodeOutput,
				Alias:   "ignored",
				Type:    "ignored",
			},
			"resource.nil": nil,
		},
		Edges: map[string][]string{
			"resource.b": {"data-source.a", "data-source.a"},
			"output.out": {"resource.b", "data-source.a"},
		},
	}

	doc := BuildDocument(dag, "demo", nil)
	require.Len(t, doc.Nodes, 4)
	assert.Equal(t, "data-source.a", doc.Nodes[0].Address)
	require.NotNil(t, doc.Nodes[0].Binding)
	assert.Nil(t, doc.Nodes[0].Binding.LibraryPath)
	assert.Equal(t, "lib", doc.Nodes[0].Binding.Alias)
	assert.Equal(t, "lookup", doc.Nodes[0].Binding.Export)

	assert.Equal(t, "output.out", doc.Nodes[1].Address)
	assert.Nil(t, doc.Nodes[1].Binding)

	assert.Equal(t, "resource.b", doc.Nodes[2].Address)
	require.NotNil(t, doc.Nodes[2].Binding)
	require.NotNil(t, doc.Nodes[2].Binding.LibraryPath)
	assert.Equal(t, "example.com/lib", *doc.Nodes[2].Binding.LibraryPath)

	assert.Equal(t, "resource.nil", doc.Nodes[3].Address)
	assert.Empty(t, doc.Nodes[3].Category)
	assert.Nil(t, doc.Nodes[3].Binding)

	assert.Equal(t, []Edge{
		{From: "output.out", To: "data-source.a"},
		{From: "output.out", To: "resource.b"},
		{From: "resource.b", To: "data-source.a"},
	}, doc.Edges)
}
