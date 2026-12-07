// Package graphprint renders a runtime DAG as either a human-readable
// indented listing or a Graphviz DOT document. Both unobin's stack
// binaries (via pkg/factorycli) and the dev CLI (cmd/unobin/root/print-graph)
// share these renderers so the two paths produce identical output for
// the same graph.
package graphprint

import (
	"fmt"
	"io"
	"slices"

	"github.com/cloudboss/unobin/pkg/runtime"
)

// Text writes the DAG to out as an indented listing: one node per
// stanza, with each outgoing edge prefixed by "->". Addresses are
// sorted lexicographically so the output is stable across runs.
func Text(out io.Writer, dag *runtime.DAG) {
	if dag == nil {
		return
	}
	addrs := sortedNodeAddresses(dag)
	for i, a := range addrs {
		if i > 0 {
			fmt.Fprintln(out)
		}
		fmt.Fprintln(out, a)
		deps := append([]string{}, dag.Edges[a]...)
		slices.Sort(deps)
		deps = slices.Compact(deps)
		for _, d := range deps {
			fmt.Fprintf(out, "  -> %s\n", d)
		}
	}
}

// DOT writes the DAG to out as a Graphviz directed graph named name.
// Edges to non-node addresses (like `input.X`) are skipped so the
// rendered graph contains only nodes the runtime actually executes.
func DOT(out io.Writer, dag *runtime.DAG, name string) {
	fmt.Fprintf(out, "digraph %q {\n", name)
	if dag == nil {
		fmt.Fprintln(out, "}")
		return
	}
	addrs := sortedNodeAddresses(dag)
	for _, a := range addrs {
		fmt.Fprintf(out, "  %q;\n", a)
	}
	for _, from := range addrs {
		deps := append([]string{}, dag.Edges[from]...)
		slices.Sort(deps)
		deps = slices.Compact(deps)
		for _, dep := range deps {
			if _, ok := dag.Nodes[dep]; !ok {
				continue
			}
			fmt.Fprintf(out, "  %q -> %q;\n", from, dep)
		}
	}
	fmt.Fprintln(out, "}")
}

func sortedNodeAddresses(dag *runtime.DAG) []string {
	if dag == nil {
		return nil
	}
	addrs := make([]string, 0, len(dag.Nodes))
	for a := range dag.Nodes {
		addrs = append(addrs, a)
	}
	slices.Sort(addrs)
	return addrs
}
