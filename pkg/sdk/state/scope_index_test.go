package state

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSnapshotScopeUpsertAndFindPreserveSortedOrder(t *testing.T) {
	snap := NewSnapshot(FactoryInfo{Name: "app"}, "dev")
	binding := &Binding{Alias: "lib", Export: "box"}

	inserted := []*Scope{
		{Address: "resource.c", Category: "resource", Binding: binding},
		{Address: "resource.a", Category: "resource", Binding: binding},
		{Address: "resource.d", Category: "resource", Binding: binding},
		{Address: "resource.b", Category: "resource", Binding: binding},
	}
	for _, sc := range inserted {
		snap.UpsertScope(sc)
	}
	require.Len(t, snap.Scopes, 4)
	assert.Equal(t, []string{
		"resource.a", "resource.b", "resource.c", "resource.d",
	}, []string{
		snap.Scopes[0].Address,
		snap.Scopes[1].Address,
		snap.Scopes[2].Address,
		snap.Scopes[3].Address,
	})
	for _, sc := range inserted {
		assert.Same(t, sc, snap.FindScope(sc.Address))
	}
	assert.Nil(t, snap.FindScope("resource.missing"))

	replacement := &Scope{
		Address:  "resource.b",
		Category: "resource",
		Binding:  &Binding{Alias: "lib", Export: "updated"},
	}
	snap.UpsertScope(replacement)
	require.Len(t, snap.Scopes, 4)
	assert.Same(t, replacement, snap.FindScope("resource.b"))

	firstBytes, err := EncodeSnapshot(snap)
	require.NoError(t, err)
	decoded, err := DecodeSnapshot(firstBytes)
	require.NoError(t, err)
	secondBytes, err := EncodeSnapshot(decoded)
	require.NoError(t, err)
	assert.Equal(t, string(firstBytes), string(secondBytes))
}
