package runtime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func TestPriorTargetsFollowPlanOrder(t *testing.T) {
	prior := &state.Snapshot{Entries: []*state.Entry{
		{Address: "resource.first"},
		{Address: "resource.item['a/b']"},
		{Address: "resource.old"},
		{Address: "action.run"},
	}}
	steps := []PlanStep{
		{Address: "resource.item['a/b']", Kind: NodeResource, Decision: DecisionDestroy},
		{Address: "resource.absent", Kind: NodeResource, Decision: DecisionDestroy},
		{Address: "action.run", Kind: NodeAction, Decision: DecisionDestroy},
		{
			Address: "resource.old", Kind: NodeResource, Decision: DecisionReplace,
			PriorBinding: &state.Binding{Alias: "old"}, Binding: &state.Binding{Alias: "new"},
		},
		{Address: "resource.first", Kind: NodeResource, Decision: DecisionDestroy},
	}
	var pointers []*PlanStep
	for i := range steps {
		pointers = append(pointers, &steps[i])
	}
	var got strings.Builder
	for _, entry := range collectDestroyStepResources(prior, pointers) {
		fmt.Fprintln(&got, "plan", entry.Address)
	}
	for _, entry := range collectRequiredPriorResources(prior, append(steps, steps[0])) {
		fmt.Fprintln(&got, "apply", entry.Address)
	}
	require.Equal(t, ubtest.ReadFixture(t, "testdata/prior-targets.txt"), got.String())
}

func TestSnapshotEntriesFindExactAddresses(t *testing.T) {
	first := &state.Entry{Address: "resource.nodes['a/b']"}
	second := &state.Entry{Address: "resource.nodes['a\\'b']"}
	index := indexSnapshotEntries(&state.Snapshot{Entries: []*state.Entry{first, second}})
	require.Same(t, first, index.find(first.Address))
	require.Same(t, second, index.find(second.Address))
	require.Nil(t, index.find("resource.nodes"))
	require.Nil(t, indexSnapshotEntries(nil).find("resource.missing"))
}

func TestRunStateEntriesAreLocalToOperation(t *testing.T) {
	first := &state.Entry{Address: "resource.first"}
	prior := &state.Snapshot{Entries: []*state.Entry{first}}
	one := &runState{prior: prior}
	require.Same(t, first, one.priorEntry(first.Address))
	second := &state.Entry{Address: "resource.second"}
	prior.Entries = append(prior.Entries, second)
	two := &runState{prior: prior}
	require.Same(t, second, two.priorEntry(second.Address))
}
