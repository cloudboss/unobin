package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/encrypters"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/sdk/state"
	"github.com/cloudboss/unobin/pkg/state/local"
)

func mustPlanAndApply(t *testing.T, exec *Executor) {
	t.Helper()
	plan, err := exec.Plan(context.Background())
	require.NoError(t, err)
	raw, err := EncodePlan(plan)
	require.NoError(t, err)
	pf, err := DecodePlan(raw)
	require.NoError(t, err)
	_, err = exec.ApplyPlan(context.Background(), pf)
	require.NoError(t, err)
}

func TestPersistenceCompositeMigrationRefreshPreservesDestroyOrder(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	attachNPComposite(t, libs, "token", "lifecycle-token-composite-body")
	store := newStateStore(t)

	// Step 1: create composite and external consumer while persisted.
	persistedExec := buildNPExecutor(t, "lifecycle-consumer", libs, store, nil)
	mustPlanAndApply(t, persistedExec)

	initialSnap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.NotNil(t, initialSnap.Find("data-source.token"))
	require.NotNil(t, initialSnap.Find("data-source.token/resource.child"))
	require.NotNil(t, initialSnap.Find("resource.one"))

	// Step 2: change composite to nonpersistent and refresh without applying first.
	unsavedRefresh := buildNPExecutor(
		t, "lifecycle-consumer", libs, store, nil, "data-source.token",
	)
	_, err = unsavedRefresh.Refresh(context.Background())
	require.NoError(t, err)

	refreshedSnap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Nil(t, refreshedSnap.Find("data-source.token"))
	require.NotNil(t, refreshedSnap.FindScope("data-source.token"))
	one := refreshedSnap.Find("resource.one")
	require.NotNil(t, one)
	require.Equal(t, []string{"data-source.token/resource.child"}, one.DependsOn)
	require.NotNil(t, one.Configuration)
	require.Equal(t, state.ProjectionTemporary, one.Configuration.Members["token"].Kind)
	require.Equal(t, "east", one.Configuration.Members["region"].Value)

	refreshedBytes, err := state.EncodeSnapshot(refreshedSnap)
	require.NoError(t, err)
	require.NotContains(t, string(refreshedBytes), "secret-")

	// Step 3: plan and apply destroy; consumer must delete before child.
	h.mu.Lock()
	h.events = nil
	h.mu.Unlock()

	destroyExec := buildNPExecutor(
		t, "lifecycle-consumer", libs, store, nil, "data-source.token",
	)
	destroyExec.Destroy = true
	mustPlanAndApply(t, destroyExec)

	h.mu.Lock()
	events := slices.Clone(h.events)
	h.mu.Unlock()

	deleteOneIdx := slices.Index(events, "delete one")
	deleteChildIdx := slices.Index(events, "delete child")
	require.NotEqual(t, -1, deleteOneIdx, "events=%v", events)
	require.NotEqual(t, -1, deleteChildIdx, "events=%v", events)
	require.Less(t, deleteOneIdx, deleteChildIdx, "events=%v", events)

	finalSnap, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Empty(t, finalSnap.Entries)
	require.Empty(t, finalSnap.Scopes)
}

func TestPersistenceCompositeMigrationRefreshRetainsManagedChildScope(t *testing.T) {
	directions := []struct {
		name           string
		initialUnsaved []string
		refreshUnsaved []string
	}{
		{
			name:           "persisted to unsaved",
			initialUnsaved: nil,
			refreshUnsaved: []string{"data-source.app"},
		},
		{
			name:           "unsaved to persisted",
			initialUnsaved: []string{"data-source.app"},
			refreshUnsaved: nil,
		},
	}

	for _, dir := range directions {
		for _, op := range []string{"refresh", "plan-apply-orphan", "destroy"} {
			t.Run(dir.name+"/"+op, func(t *testing.T) {
				h := &npHarness{stableSecret: len(dir.initialUnsaved) == 0}
				libs := newNPLibraries(h, "1.2")
				attachNPComposite(t, libs, "local", "lifecycle-local-auth-body")
				store := newStateStore(t)

				initExec := buildNPExecutor(
					t, "lifecycle-local-auth", libs, store, nil, dir.initialUnsaved...,
				)
				mustPlanAndApply(t, initExec)
				h.mu.Lock()
				h.stableSecret = false
				h.mu.Unlock()

				refreshExec := buildNPExecutor(
					t, "lifecycle-local-auth", libs, store, nil, dir.refreshUnsaved...,
				)
				_, err := refreshExec.Refresh(context.Background())
				require.NoError(t, err)

				snap, err := store.Current(t.Context())
				require.NoError(t, err)
				require.NotNil(t, snap.FindScope("data-source.app"))
				require.NotNil(t, snap.Find("data-source.app/resource.child"))

				// Remove the composite declaration from source completely.
				removedExec := buildNPExecutor(t, "lifecycle-empty", libs, store, nil)
				switch op {
				case "refresh":
					res, err := removedExec.Refresh(context.Background())
					require.NoError(t, err)
					require.Equal(t, 1, res.Refreshed)
				case "plan-apply-orphan":
					mustPlanAndApply(t, removedExec)
					after, err := store.Current(t.Context())
					require.NoError(t, err)
					require.Empty(t, after.Entries)
					require.Empty(t, after.Scopes)
				case "destroy":
					removedExec.Destroy = true
					mustPlanAndApply(t, removedExec)
					after, err := store.Current(t.Context())
					require.NoError(t, err)
					require.Empty(t, after.Entries)
					require.Empty(t, after.Scopes)
				}
			})
		}
	}
}

func TestPersistenceCompositeMigrationMoveFailureRetainsManagedChildScope(t *testing.T) {
	t.Run("persisted moved to unsaved with failing lookup keeps moved scope", func(t *testing.T) {
		h := &npHarness{stableSecret: true}
		libs := newNPLibraries(h, "1.2")
		attachNPComposite(t, libs, "local", "lifecycle-local-auth-body")
		store := newStateStore(t)

		initExec := buildNPExecutor(t, "lifecycle-local-auth", libs, store, nil)
		mustPlanAndApply(t, initExec)
		h.mu.Lock()
		h.stableSecret = false
		h.mu.Unlock()

		movedPlanExec := buildNPExecutor(
			t, "lifecycle-local-auth-moved", libs, store, nil, "data-source.moved",
		)
		plan, err := movedPlanExec.Plan(context.Background())
		require.NoError(t, err)
		planBytes, err := EncodePlan(plan)
		require.NoError(t, err)
		pf, err := DecodePlan(planBytes)
		require.NoError(t, err)

		h.mu.Lock()
		h.lookupFail = errors.New("auth service unavailable")
		h.mu.Unlock()

		movedApplyExec := buildNPExecutor(
			t, "lifecycle-local-auth-moved", libs, store, nil, "data-source.moved",
		)
		_, err = movedApplyExec.ApplyPlan(context.Background(), pf)
		require.ErrorContains(t, err, "auth service unavailable")

		snap, err := store.Current(t.Context())
		require.NoError(t, err)
		require.NotNil(t, snap.FindScope("data-source.moved"))
		require.NotNil(t, snap.Find("data-source.moved/resource.child"))

		h.mu.Lock()
		h.lookupFail = nil
		h.mu.Unlock()

		// After removing the moved declaration, destroy still works via moved scope.
		destroyExec := buildNPExecutor(t, "lifecycle-empty", libs, store, nil)
		destroyExec.Destroy = true
		mustPlanAndApply(t, destroyExec)

		after, err := store.Current(t.Context())
		require.NoError(t, err)
		require.Empty(t, after.Entries)
		require.Empty(t, after.Scopes)
	})

	t.Run("already unsaved composite moves scope and child cleanly", func(t *testing.T) {
		h := &npHarness{}
		libs := newNPLibraries(h, "1.2")
		attachNPComposite(t, libs, "local", "lifecycle-local-auth-body")
		store := newStateStore(t)

		initExec := buildNPExecutor(
			t, "lifecycle-local-auth", libs, store, nil, "data-source.app",
		)
		mustPlanAndApply(t, initExec)

		before, err := store.Current(t.Context())
		require.NoError(t, err)
		require.Nil(t, before.Find("data-source.app"))
		require.NotNil(t, before.FindScope("data-source.app"))

		movedExec := buildNPExecutor(
			t, "lifecycle-local-auth-moved", libs, store, nil, "data-source.moved",
		)
		plan, err := movedExec.Plan(context.Background())
		require.NoError(t, err)
		for _, step := range plan.Steps {
			if step.Address == "data-source.moved/resource.child" {
				require.Equal(t, DecisionNoOp, step.Decision)
			}
		}
		planBytes, err := EncodePlan(plan)
		require.NoError(t, err)
		pf, err := DecodePlan(planBytes)
		require.NoError(t, err)
		_, err = movedExec.ApplyPlan(context.Background(), pf)
		require.NoError(t, err)

		after, err := store.Current(t.Context())
		require.NoError(t, err)
		require.Nil(t, after.FindScope("data-source.app"))
		require.NotNil(t, after.FindScope("data-source.moved"))
		require.NotNil(t, after.Find("data-source.moved/resource.child"))
	})
}

func TestRemovedCompositeLocalLookupSucceedsAndMissingCallerInputFailsBeforeMutation(t *testing.T) {
	t.Run("removed composite runs local nonpersistent lookup", func(t *testing.T) {
		h := &npHarness{}
		libs := newNPLibraries(h, "1.2")
		attachNPComposite(t, libs, "local", "lifecycle-local-auth-body")
		store := newStateStore(t)

		initExec := buildNPExecutor(
			t, "lifecycle-local-auth", libs, store, nil, "data-source.app",
		)
		mustPlanAndApply(t, initExec)

		h.mu.Lock()
		h.resourceReadConfigs = nil
		h.resourceDeleteConfigs = nil
		h.mu.Unlock()

		removedExec := buildNPExecutor(t, "lifecycle-empty", libs, store, nil)
		res, err := removedExec.Refresh(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, res.Refreshed)
		require.Len(t, h.resourceReadConfigs, 1)
		require.Contains(t, h.resourceReadConfigs[0].Token, "secret-admin-")

		destroyExec := buildNPExecutor(t, "lifecycle-empty", libs, store, nil)
		destroyExec.Destroy = true
		mustPlanAndApply(t, destroyExec)
		require.Len(t, h.resourceDeleteConfigs, 1)
		require.Contains(t, h.resourceDeleteConfigs[0].Token, "secret-admin-")
	})

	t.Run("removed composite missing caller input fails before mutation", func(t *testing.T) {
		h := &npHarness{}
		libs := newNPLibraries(h, "1.2")
		attachNPComposite(t, libs, "caller", "lifecycle-caller-secret-body")
		store := newStateStore(t)

		initExec := buildNPExecutor(
			t, "lifecycle-caller-secret", libs, store, nil,
			"data-source.session", "data-source.app",
		)
		mustPlanAndApply(t, initExec)

		h.mu.Lock()
		h.events = nil
		h.mu.Unlock()

		removedRefresh := buildNPExecutor(t, "lifecycle-empty", libs, store, nil)
		_, err := removedRefresh.Refresh(context.Background())
		require.Error(t, err)
		require.ErrorContains(t, err, "data-source.app/resource.child")
		require.ErrorContains(t, err, "data-source.app")
		require.ErrorContains(t, err, "token")
		require.Empty(t, h.events)

		removedDestroy := buildNPExecutor(t, "lifecycle-empty", libs, store, nil)
		removedDestroy.Destroy = true
		_, err = removedDestroy.Plan(context.Background())
		require.Error(t, err)
		require.ErrorContains(t, err, "data-source.app/resource.child")
		require.ErrorContains(t, err, "data-source.app")
		require.ErrorContains(t, err, "token")
		require.Empty(t, h.events)

		// Restoring the composite call in source allows clean destroy.
		restoredDestroy := buildNPExecutor(
			t, "lifecycle-caller-secret", libs, store, nil,
			"data-source.session", "data-source.app",
		)
		restoredDestroy.Destroy = true
		mustPlanAndApply(t, restoredDestroy)
		after, err := store.Current(t.Context())
		require.NoError(t, err)
		require.Empty(t, after.Entries)
		require.Empty(t, after.Scopes)
	})
}

func TestLegacyV2SnapshotMigrationStripsTemporaryConfigFields(t *testing.T) {
	h := &npHarness{}
	libs := newNPLibraries(h, "1.2")
	store := newStateStore(t)

	legacyJSON := []byte(`{
  "format-version": 2,
  "factory": {"name": "np-test", "version": "v1", "content-revision": "r1"},
  "stack": "prod",
  "entries": [
    {
      "address": "data-source.session",
      "composite": false,
      "category": "data-source",
      "binding": {"alias": "auth", "library-path": "example.com/auth", "kind": "lookup"},
      "inputs": {"key": "k"},
      "outputs": {"secret": "legacy-v2-secret-value"}
    },
    {
      "address": "resource.item",
      "composite": false,
      "category": "resource",
      "binding": {"alias": "example", "library-path": "example.com/example", "kind": "item"},
      "schema-version": 1,
      "inputs": {"name": "one"},
      "outputs": {"id": "id-one"},
      "configuration": {"region": "east", "token": "legacy-v2-secret-value"}
    }
  ]
}`)
	legacySnap, err := state.DecodeSnapshot(legacyJSON)
	require.NoError(t, err)
	require.Equal(t, state.LegacyFormatVersion, legacySnap.ImportedFormatVersion)

	rev, err := store.Write(t.Context(), legacySnap)
	require.NoError(t, err)
	require.NoError(t, store.SetCurrent(t.Context(), rev))

	refreshExec := buildNPExecutor(
		t, "consumers", libs, store, map[string]any{"region": "east"}, "data-source.session",
	)
	_, err = refreshExec.Refresh(context.Background())
	require.NoError(t, err)

	after, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Nil(t, after.Find("data-source.session"))
	item := after.Find("resource.item")
	require.NotNil(t, item)
	require.NotNil(t, item.Configuration)
	require.Equal(t, state.ProjectionTemporary, item.Configuration.Members["token"].Kind)
	require.Equal(t, "east", item.Configuration.Members["region"].Value)

	afterBytes, err := state.EncodeSnapshot(after)
	require.NoError(t, err)
	require.NotContains(t, string(afterBytes), "legacy-v2-secret-value")
	require.NotContains(t, string(afterBytes), "secret-")
}

type legacyNestedConfig struct {
	Region   string            `ub:"region"`
	Token    string            `ub:"token,allow-nonpersistent"`
	Session  npSessionConfig   `ub:"session"`
	Sessions []npSessionConfig `ub:"sessions"`
}

type legacyNestedItem struct {
	Name string `ub:"name"`
}

func (r *legacyNestedItem) Create(
	_ context.Context, _ *legacyNestedConfig,
) (*npItemOutput, error) {
	return &npItemOutput{ID: "id-" + r.Name}, nil
}

func (r *legacyNestedItem) Read(
	_ context.Context,
	_ *legacyNestedConfig,
	prior Prior[legacyNestedItem, *npItemOutput, *legacyNestedConfig],
) (*npItemOutput, error) {
	return prior.Outputs, nil
}

func (r *legacyNestedItem) Update(
	_ context.Context,
	_ *legacyNestedConfig,
	_ Prior[legacyNestedItem, *npItemOutput, *legacyNestedConfig],
) (*npItemOutput, error) {
	return &npItemOutput{ID: "id-" + r.Name}, nil
}

func (r *legacyNestedItem) Delete(
	_ context.Context,
	_ *legacyNestedConfig,
	_ Prior[legacyNestedItem, *npItemOutput, *legacyNestedConfig],
) error {
	return nil
}

func TestLegacyV2SnapshotMigrationWithoutLiveProjectionScrubsAllowedPaths(t *testing.T) {
	root := t.TempDir()
	store, err := local.NewStore(root, "test-stack", "prod", encrypters.Noop{})
	require.NoError(t, err)
	libs := map[string]*Library{
		"example": {
			Name:          "example",
			LibraryPath:   "example.com/example",
			Compatibility: LibraryCompatibility{RequiredAPI: "1.2"},
			Configuration: &cfg.ConfigurationType[*legacyNestedConfig]{
				New: func() *legacyNestedConfig { return &legacyNestedConfig{} },
			},
			Resources: map[string]ResourceRegistration{
				"item": MakeResourceWith[legacyNestedItem, *npItemOutput, *legacyNestedConfig](
					ResourceDefinition[legacyNestedItem, *npItemOutput, *legacyNestedConfig]{
						SchemaVersion: 1,
					},
					func() *legacyNestedItem { return &legacyNestedItem{} },
				),
			},
		},
	}

	legacyJSON := []byte(`{
  "format-version": 2,
  "factory": {"name": "np-test", "version": "v1", "content-revision": "r1"},
  "stack": "prod",
  "entries": [
    {
      "address": "resource.item",
      "composite": false,
      "category": "resource",
      "binding": {"alias": "example", "library-path": "example.com/example", "kind": "item"},
      "schema-version": 1,
      "inputs": {"name": "one"},
      "outputs": {"id": "id-one"},
      "configuration": {
        "region": "east",
        "token": "legacy-top-secret",
        "session": {"name": "primary", "token": "legacy-session-secret"},
        "sessions": [
          {"name": "s1", "token": "legacy-list-secret-1"},
          {"name": "s2", "token": "legacy-list-secret-2"}
        ]
      }
    }
  ]
}`)
	legacySnap, err := state.DecodeSnapshot(legacyJSON)
	require.NoError(t, err)
	require.Equal(t, state.LegacyFormatVersion, legacySnap.ImportedFormatVersion)

	const legacyRev = "2026-01-01T00:00:00Z"
	sealed, err := state.Seal(t.Context(), legacyJSON, state.PayloadTypeState, encrypters.Noop{})
	require.NoError(t, err)
	snapPath := filepath.Join(root, "test-stack", "prod", "snapshots", legacyRev+".json.enc")
	require.NoError(t, os.WriteFile(snapPath, sealed, 0o600))
	require.NoError(t, store.SetCurrent(t.Context(), legacyRev))

	before, err := store.Current(t.Context())
	require.NoError(t, err)
	require.Equal(t, state.LegacyFormatVersion, before.ImportedFormatVersion)

	// Refresh with no live configuration block for example so scrubbing must
	// fall back to the library's allow-nonpersistent paths.
	refreshExec := buildNPExecutor(t, "lifecycle-empty", libs, store, nil)
	res, err := refreshExec.Refresh(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, res.Refreshed)
	require.Equal(t, 0, res.Dropped)

	after, err := store.Current(t.Context())
	require.NoError(t, err)
	item := after.Find("resource.item")
	require.NotNil(t, item)
	require.NotNil(t, item.Configuration)

	require.Equal(t, "east", item.Configuration.Members["region"].Value)
	require.Equal(t, state.ProjectionTemporary, item.Configuration.Members["token"].Kind)

	session := item.Configuration.Members["session"]
	require.Equal(t, state.ProjectionObject, session.Kind)
	require.Equal(t, "primary", session.Members["name"].Value)
	require.Equal(t, state.ProjectionTemporary, session.Members["token"].Kind)

	sessions := item.Configuration.Members["sessions"]
	require.Equal(t, state.ProjectionList, sessions.Kind)
	require.Len(t, sessions.Items, 2)
	for i, wantName := range []string{"s1", "s2"} {
		member := sessions.Items[i]
		require.Equal(t, state.ProjectionObject, member.Kind)
		require.Equal(t, wantName, member.Members["name"].Value)
		require.Equal(t, state.ProjectionTemporary, member.Members["token"].Kind)
	}

	afterBytes, err := state.EncodeSnapshot(after)
	require.NoError(t, err)
	encoded := string(afterBytes)
	require.Contains(t, encoded, "east")
	require.Contains(t, encoded, "primary")
	require.Contains(t, encoded, "s1")
	require.Contains(t, encoded, "s2")
	require.NotContains(t, encoded, "legacy-top-secret")
	require.NotContains(t, encoded, "legacy-session-secret")
	require.NotContains(t, encoded, "legacy-list-secret-1")
	require.NotContains(t, encoded, "legacy-list-secret-2")
}

type failingWriteBackend struct {
	state.Backend
	failWrite        error
	failSetCurrent   error
	failAfterPublish bool
}

func (b *failingWriteBackend) Write(ctx context.Context, s *state.Snapshot) (string, error) {
	if b.failWrite != nil {
		return "", b.failWrite
	}
	return b.Backend.Write(ctx, s)
}

func (b *failingWriteBackend) SetCurrent(ctx context.Context, rev string) error {
	if b.failSetCurrent != nil {
		return b.failSetCurrent
	}
	if err := b.Backend.SetCurrent(ctx, rev); err != nil {
		return err
	}
	if b.failAfterPublish {
		return errors.New("sync failed")
	}
	return nil
}

func TestNonpersistentRefreshConsumerNotFoundAndStoreFailurePreservesPriorRevision(t *testing.T) {
	t.Run("consumer not found drops consumer and keeps child scope", func(t *testing.T) {
		h := &npHarness{}
		libs := newNPLibraries(h, "1.2")
		attachNPComposite(t, libs, "token", "lifecycle-token-composite-body")
		store := newStateStore(t)

		initExec := buildNPExecutor(t, "lifecycle-consumer", libs, store, nil)
		mustPlanAndApply(t, initExec)

		h.mu.Lock()
		h.missingItems = map[string]bool{"one": true}
		h.mu.Unlock()

		refreshExec := buildNPExecutor(
			t, "lifecycle-consumer", libs, store, nil, "data-source.token",
		)
		res, err := refreshExec.Refresh(context.Background())
		require.NoError(t, err)
		require.Equal(t, 1, res.Dropped)
		require.Equal(t, 1, res.Refreshed)

		snap, err := store.Current(t.Context())
		require.NoError(t, err)
		require.Nil(t, snap.Find("resource.one"))
		require.Nil(t, snap.Find("data-source.token"))
		require.NotNil(t, snap.Find("data-source.token/resource.child"))
		require.NotNil(t, snap.FindScope("data-source.token"))
	})

	t.Run("store write or set-current failure leaves prior revision intact", func(t *testing.T) {
		for _, mode := range []string{"write", "set-current"} {
			t.Run(mode, func(t *testing.T) {
				h := &npHarness{}
				libs := newNPLibraries(h, "1.2")
				attachNPComposite(t, libs, "token", "lifecycle-token-composite-body")
				baseStore := newStateStore(t)

				initExec := buildNPExecutor(t, "lifecycle-consumer", libs, baseStore, nil)
				mustPlanAndApply(t, initExec)

				beforeRev, err := baseStore.CurrentRev(t.Context())
				require.NoError(t, err)

				failing := &failingWriteBackend{Backend: baseStore}
				if mode == "write" {
					failing.failWrite = errors.New("disk full")
				} else {
					failing.failSetCurrent = errors.New("atomic swap failed")
				}

				refreshExec := buildNPExecutor(
					t, "lifecycle-consumer", libs, failing, nil, "data-source.token",
				)
				_, err = refreshExec.Refresh(context.Background())
				require.Error(t, err)

				afterRev, err := baseStore.CurrentRev(t.Context())
				require.NoError(t, err)
				require.Equal(t, beforeRev, afterRev)
			})
		}
	})
}
