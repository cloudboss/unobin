package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type snapshotAction struct {
	Echo  string
	value any
	runs  int
}

func (a *snapshotAction) Run(context.Context, any) (any, error) {
	a.runs++
	return map[string]any{"value": a.value}, nil
}

func TestLargePlanAndSnapshot(t *testing.T) {
	var got strings.Builder
	items := make(map[string]any, 10_000)
	for i := range 10_000 {
		items[strconv.Itoa(i)] = fmt.Sprintf("item-%04d", i)
	}
	src := ubtest.ReadValidFixture(t, "testdata/ub/instance-domain", "empty")
	info := state.FactoryInfo{Name: "test-stack"}
	exec := planTestExecutor(t, src, dataPlanModules(nil, nil), newStateStore(t), info)
	exec.Inputs = map[string]any{"items": items}
	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)
	data, err := EncodePlan(plan)
	require.NoError(t, err)
	saved, err := DecodePlan(data)
	require.NoError(t, err)
	require.Equal(t, exec.Inputs, saved.Inputs)
	require.Equal(t, len(plan.Steps), len(saved.Steps))
	resources := 0
	for i, step := range saved.Steps {
		require.Equal(t, *plan.Steps[i], step)
		if step.Kind == NodeResource {
			resources++
		}
	}
	fmt.Fprintln(&got, "resource steps", resources)

	values := make([]any, 100_000)
	for i := range values {
		values[i] = int64(i)
	}
	inputs := map[string]any{"items": values}
	data, err = EncodePlan(&Plan{Stack: "prod", Inputs: inputs})
	require.NoError(t, err)
	saved, err = DecodePlan(data)
	require.NoError(t, err)
	require.Equal(t, inputs, saved.Inputs)
	fmt.Fprintln(&got, "input values", len(values))

	snap := state.NewSnapshot(info, "prod")
	snap.Outputs = inputs
	data, err = json.MarshalIndent(snap, "", "  ")
	require.NoError(t, err)
	restored, err := state.DecodeSnapshot(data)
	require.NoError(t, err)
	require.Equal(t, snap, restored)
	fmt.Fprintln(&got, "restored values", len(restored.Outputs["items"].([]any)))
	require.Equal(t, ubtest.ReadFixture(t, "testdata/large-plan.txt"), got.String())
}

func TestSavedDocumentDepth(t *testing.T) {
	var got strings.Builder
	var value any = int64(1)
	for i := 1; i <= 255; i++ {
		value = []any{value}
		if i < 253 {
			continue
		}
		fields := map[string]any{"nested": value}
		data, planErr := EncodePlan(&Plan{Stack: "prod", Inputs: fields})
		if planErr == nil {
			plan, err := DecodePlan(data)
			require.NoError(t, err)
			require.Equal(t, fields, plan.Inputs)
		}
		snap := state.NewSnapshot(state.FactoryInfo{Name: "test-stack"}, "prod")
		snap.Outputs = fields
		data, stateErr := state.EncodeSnapshot(snap)
		if stateErr == nil {
			saved, err := state.DecodeSnapshot(data)
			require.NoError(t, err)
			require.Equal(t, snap, saved)
		}
		fmt.Fprintln(&got, i+2, planErr, stateErr)
	}
	require.Equal(t, ubtest.ReadFixture(t, "testdata/saved-depth.txt"), got.String())
}

func TestActionCheckpoint(t *testing.T) {
	ubtest.Run(t, "testdata/ub/checkpoint", func(_ string, src []byte) (string, []string) {
		var got strings.Builder
		values := make([]any, 100_000)
		for i := range values {
			values[i] = int64(i)
		}
		action := &snapshotAction{value: values}
		libs := testModules()
		libs["core"].Actions["echo"] = MakeActionWith[snapshotAction, any, any](
			func() *snapshotAction { return action },
		)
		info := state.FactoryInfo{Name: "test-stack"}
		store := newStateStore(t)
		exec := planTestExecutor(t, string(src), libs, store, info)
		exec.Inputs = map[string]any{"name": "first"}
		result, err := planAndApply(exec)
		if err != nil {
			return err.Error(), nil
		}
		snap, err := store.Get(t.Context(), result.WrittenRev)
		if err != nil {
			return err.Error(), nil
		}
		entry := snap.Find("action.emit")
		require.NotNil(t, entry)
		require.Equal(t, map[string]any{"value": values}, entry.Outputs)
		fmt.Fprintln(&got, "saved", entry.Inputs, action.runs)
		exec.Inputs["name"] = "second"
		action.value = int64(1)
		for range 256 {
			action.value = []any{action.value}
		}
		_, applyErr := planAndApply(exec)
		current, err := store.CurrentRev(t.Context())
		require.NoError(t, err)
		fmt.Fprintln(&got, "runs", action.runs, applyErr)
		fmt.Fprintln(&got, "first revision current", result.WrittenRev == current)
		after, err := store.Current(t.Context())
		require.NoError(t, err)
		require.Equal(t, snap, after)
		return got.String(), nil
	})
}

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
