package runtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestCompositeStateMovesAfterAliasRename(t *testing.T) {
	var c resourceCounters
	leafLibs := resourceModules(&c)
	leafLibs["core"] = LibraryWithPath(leafLibs["core"], "example.com/core")
	compSrc := ubtest.ReadValidFixture(
		t, "testdata/ub/state-moves-plan", "composite-alias-rename-bundle",
	)
	compParsed, err := lang.ParseSource("<comp>", []byte(compSrc))
	require.NoError(t, err)
	compSyntax, lowerErrs := syntax.LowerFile(compParsed)
	require.NoError(t, lowerErrs.Err())
	compBody := compSyntax.Library.Exports[0].Body

	compLib := LibraryWithPath(&Library{
		ResourceComposites: map[string]*CompositeType{
			"bundle": {
				SyntaxBody: &compBody,
				Libraries:  leafLibs,
			},
		},
	}, "example.com/comp")
	libs := map[string]*Library{"newmod": compLib}

	factorySrc := ubtest.ReadValidFixture(
		t, "testdata/ub/state-moves-plan", "composite-alias-rename-factory",
	)
	store := newStateStore(t)
	stack := state.FactoryInfo{Name: "test-stack", Version: "v0", ContentRevision: "c0"}
	snap := &state.Snapshot{
		FormatVersion: state.CurrentFormatVersion,
		Factory:       stack,
		Stack:         store.Stack(),
		Scopes: []*state.Scope{{
			Address:  "resource.app",
			Category: string(NodeResource),
			Binding:  &state.Binding{Alias: "oldmod", LibraryPath: "example.com/comp", Export: "bundle"},
		}},
		Entries: []*state.Entry{{
			Address:       "resource.app/resource.old-leaf",
			Category:      string(NodeResource),
			Binding:       &state.Binding{Alias: "core", LibraryPath: "example.com/core", Export: "thing"},
			SchemaVersion: 1,
			Inputs:        map[string]any{"name": "v"},
			Outputs:       map[string]any{"id": "1"},
		}},
	}
	rev, err := store.Write(t.Context(), snap)
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), rev))

	exec := applyPlanTestExecutor(t, factorySrc, libs, store, stack)
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	require.Len(t, plan.StateMoves, 1)
	assert.Equal(t, "resource.app/resource.old-leaf", plan.StateMoves[0].From)
	assert.Equal(t, "resource.app/resource.new-leaf", plan.StateMoves[0].To)
}

func TestChainedCompositeAndChildScopeMoves(t *testing.T) {
	innerBody := syntax.FactoryBody{}
	outerBody := syntax.FactoryBody{}
	innerBinding := &state.Binding{Alias: "inner", LibraryPath: "example.com/inner", Export: "sub"}
	outerBinding := &state.Binding{Alias: "outer", LibraryPath: "example.com/outer", Export: "top"}
	leafBinding := &state.Binding{Alias: "core", LibraryPath: "example.com/core", Export: "thing"}

	dag := &DAG{
		Nodes: map[string]*Node{
			"resource.b": {
				Address:             "resource.b",
				Kind:                NodeResource,
				Alias:               "outer",
				LibraryPath:         "example.com/outer",
				Type:                "top",
				CompositeSyntaxBody: &outerBody,
			},
			"resource.b/resource.d": {
				Address:             "resource.b/resource.d",
				Kind:                NodeResource,
				Alias:               "inner",
				LibraryPath:         "example.com/inner",
				Type:                "sub",
				CompositeSyntaxBody: &innerBody,
			},
			"resource.b/resource.d/resource.r": {
				Address:     "resource.b/resource.d/resource.r",
				Kind:        NodeResource,
				Alias:       "core",
				LibraryPath: "example.com/core",
				Type:        "thing",
			},
			"resource.after": {
				Address:     "resource.after",
				Kind:        NodeResource,
				Alias:       "core",
				LibraryPath: "example.com/core",
				Type:        "thing",
			},
		},
	}
	snap := &state.Snapshot{
		FormatVersion: state.CurrentFormatVersion,
		Scopes: []*state.Scope{
			{Address: "resource.a", Category: string(NodeResource), Binding: outerBinding},
			{
				Address:  "resource.a/resource.c",
				Parent:   "resource.a",
				Category: string(NodeResource),
				Binding:  innerBinding,
			},
		},
		Entries: []*state.Entry{
			{
				Address:       "resource.a/resource.c/resource.r",
				Category:      string(NodeResource),
				Binding:       leafBinding,
				SchemaVersion: 1,
				Inputs:        map[string]any{"name": "r"},
			},
			{
				Address:       "resource.after",
				Category:      string(NodeResource),
				Binding:       leafBinding,
				SchemaVersion: 1,
				DependsOn:     []string{"resource.a/resource.c/resource.r"},
			},
		},
	}
	specs := []EntryMoveSpec{
		{From: EntryRef{Address: "resource.a"}, To: EntryRef{Address: "resource.b"}},
		{From: EntryRef{Address: "resource.b/resource.c"}, To: EntryRef{Address: "resource.b/resource.d"}},
	}

	var c resourceCounters
	libs := resourceModules(&c)
	out, _, err := ApplyEntryMoves(snap, dag, libs, specs, EntryMoveIdempotent)
	require.NoError(t, err)
	assert.NotNil(t, out.Find("resource.b/resource.d/resource.r"))
	assert.NotNil(t, out.FindScope("resource.b/resource.d"))
	assert.Nil(t, out.FindScope("resource.b/resource.c"))
	after := out.Find("resource.after")
	require.NotNil(t, after)
	assert.Equal(t, []string{"resource.b/resource.d/resource.r"}, after.DependsOn)
}
