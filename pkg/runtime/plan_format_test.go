package runtime

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestDecodeLegacyV2PlanAdapter(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "v2_plan.json"))
	require.NoError(t, err)

	pf, err := DecodePlan(raw)
	require.NoError(t, err)
	require.Equal(t, PlanFormatVersion, pf.FormatVersion)
	require.Equal(t, LegacyPlanFormatVersion, pf.ImportedFormatVersion)
	require.Len(t, pf.Steps, 1)

	step := pf.Steps[0]
	cfgMap, err := step.Configuration.PublicMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"region": "us-east-1", "retries": int64(3)}, cfgMap)

	priorCfgMap, err := step.PriorConfiguration.PublicMap()
	require.NoError(t, err)
	require.Equal(t, map[string]any{"region": "us-east-1", "retries": int64(2)}, priorCfgMap)

	// Re-encoding writes format 3.
	reencoded, err := EncodePlan(&Plan{
		Factory: state.FactoryInfo{
			Name:            pf.Factory.Name,
			Version:         pf.Factory.Version,
			ContentRevision: pf.Factory.ContentRevision,
		},
		Stack:    pf.Stack,
		StateRev: pf.StateRev,
		Inputs:   pf.Inputs,
		Steps:    []*PlanStep{&step},
	})
	require.NoError(t, err)
	require.Contains(t, string(reencoded), `"format-version": 3`)

	v3, err := DecodePlan(reencoded)
	require.NoError(t, err)
	require.Equal(t, 0, v3.ImportedFormatVersion)
	require.Equal(t, step.Configuration, v3.Steps[0].Configuration)
	require.Equal(t, step.PriorConfiguration, v3.Steps[0].PriorConfiguration)
}

func TestFormat3PlanProjectionsValidatePendingAndTemporary(t *testing.T) {
	pendingCfg := &state.Projection{
		Kind: state.ProjectionObject,
		Members: map[string]state.Projection{
			"region": {Kind: state.ProjectionKnown, Type: "string", Value: "east"},
			"token":  {Kind: state.ProjectionTemporary},
			"host": {
				Kind:    state.ProjectionPending,
				Allowed: []state.Classification{state.ClassificationPublic},
				Prerequisites: []state.Prerequisite{
					{Address: "resource.cluster.endpoint", View: "desired"},
				},
			},
		},
	}
	plan := &Plan{
		Factory: state.FactoryInfo{Name: "app", Version: "v1", ContentRevision: "r1"},
		Stack:   "dev",
		Steps: []*PlanStep{{
			Address:       "resource.item",
			Kind:          NodeResource,
			Decision:      DecisionCreate,
			Configuration: pendingCfg,
		}},
	}
	encoded, err := EncodePlan(plan)
	require.NoError(t, err)
	decoded, err := DecodePlan(encoded)
	require.NoError(t, err)
	require.Equal(t, pendingCfg, decoded.Steps[0].Configuration)

	// PriorConfiguration cannot contain pending projections.
	bad := &Plan{
		Factory: plan.Factory,
		Stack:   plan.Stack,
		Steps: []*PlanStep{{
			Address:            "resource.item",
			Kind:               NodeResource,
			Decision:           DecisionUpdate,
			PriorConfiguration: pendingCfg,
		}},
	}
	_, err = EncodePlan(bad)
	require.ErrorContains(t, err, "prior-configuration cannot contain pending")
}

func TestApplyEntryMovesRewritesScopeCatalog(t *testing.T) {
	snap := state.NewSnapshot(state.FactoryInfo{Name: "app"}, "dev")
	snap.Scopes = []*state.Scope{
		{
			Address:  "data-source.old",
			Category: "data-source",
			Binding:  &state.Binding{Alias: "bundle", LibraryPath: "example.com/bundle", Export: "ctx"},
			Arguments: &state.Projection{
				Kind: state.ProjectionObject,
				Members: map[string]state.Projection{
					"region": {Kind: state.ProjectionKnown, Type: "string", Value: "east"},
					"token":  {Kind: state.ProjectionTemporary},
				},
			},
		},
	}
	snap.Entries = []*state.Entry{
		{
			Address:       "data-source.old/resource.vm",
			Category:      "resource",
			Composite:     false,
			SchemaVersion: 1,
			Binding:       &state.Binding{Alias: "aws", LibraryPath: "example.com/aws", Export: "instance"},
		},
	}
	libs := stateMovesLibs()
	comp := moveCompositeNodeWithBinding("data-source.new", NodeDataSource, "bundle", "ctx")
	comp.Libraries = libs
	child := moveNodeWithBinding("data-source.new/resource.vm", NodeResource, "aws", "instance")
	child.Composite = "data-source.new"
	dag := moveDAG(comp, child)
	moved, results, err := ApplyEntryMoves(snap, dag, libs, []EntryMoveSpec{{
		From: EntryRef{Address: "data-source.old"},
		To:   EntryRef{Address: "data-source.new"},
	}}, EntryMoveStrict)
	require.NoError(t, err)
	require.Equal(t, []EntryMoveResult{
		{
			From: EntryRef{Address: "data-source.old/resource.vm"},
			To:   EntryRef{Address: "data-source.new/resource.vm"},
		},
		{From: EntryRef{Address: "data-source.old"}, To: EntryRef{Address: "data-source.new"}},
	}, results)
	require.NotNil(t, moved.Find("data-source.new/resource.vm"))
	sc := moved.FindScope("data-source.new")
	require.NotNil(t, sc)
	require.Equal(t, "", sc.Parent)
	require.Equal(t, snap.Scopes[0].Arguments, sc.Arguments)
}
