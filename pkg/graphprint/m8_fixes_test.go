package graphprint

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/cloudboss/unobin/pkg/runtime"
)

func TestNilDAGAndDeduplicatedEdges(t *testing.T) {
	var buf bytes.Buffer
	Text(&buf, nil)
	assert.Empty(t, buf.String())

	DOT(&buf, nil, "empty")
	assert.Equal(t, "digraph \"empty\" {\n}\n", buf.String())

	dag := &runtime.DAG{
		Nodes: map[string]*runtime.Node{
			"resource.a": {},
			"resource.b": {},
		},
		Edges: map[string][]string{
			"resource.b": {"resource.a", "resource.a"},
		},
	}
	buf.Reset()
	Text(&buf, dag)
	assert.Equal(t, "resource.a\n\nresource.b\n  -> resource.a\n", buf.String())

	buf.Reset()
	DOT(&buf, dag, "g")
	assert.Equal(t, 1, bytes.Count(buf.Bytes(), []byte(`"resource.b" -> "resource.a";`)))
}
