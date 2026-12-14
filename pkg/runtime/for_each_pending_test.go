package runtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

type pendingClusterIn struct {
	Base string `ub:"base"`
}

type pendingClusterOut struct {
	Name string `ub:"name"`
	ID   string `ub:"id"`
}

func (r *pendingClusterIn) Create(_ context.Context, _ any) (*pendingClusterOut, error) {
	return &pendingClusterOut{Name: r.Base + "-live", ID: "id-" + r.Base}, nil
}

func (r *pendingClusterIn) Read(
	_ context.Context, _ any, prior Prior[pendingClusterIn, *pendingClusterOut, any],
) (*pendingClusterOut, error) {
	return prior.Outputs, nil
}

func (r *pendingClusterIn) Update(
	_ context.Context, _ any, _ Prior[pendingClusterIn, *pendingClusterOut, any],
) (*pendingClusterOut, error) {
	return &pendingClusterOut{Name: r.Base + "-live", ID: "id-" + r.Base}, nil
}

func (r *pendingClusterIn) Delete(
	_ context.Context, _ any, _ Prior[pendingClusterIn, *pendingClusterOut, any],
) error {
	return nil
}

type pendingLogGroupIn struct {
	Name string `ub:"name"`
	Tag  string `ub:"tag,omitempty"`
}

type pendingLogGroupOut struct {
	ID   string `ub:"id"`
	Name string `ub:"name"`
}

func (r *pendingLogGroupIn) Create(_ context.Context, _ any) (*pendingLogGroupOut, error) {
	return &pendingLogGroupOut{ID: "lg:" + r.Name, Name: r.Name}, nil
}

func (r *pendingLogGroupIn) Read(
	_ context.Context, _ any, prior Prior[pendingLogGroupIn, *pendingLogGroupOut, any],
) (*pendingLogGroupOut, error) {
	return prior.Outputs, nil
}

func (r *pendingLogGroupIn) Update(
	_ context.Context, _ any, _ Prior[pendingLogGroupIn, *pendingLogGroupOut, any],
) (*pendingLogGroupOut, error) {
	return &pendingLogGroupOut{ID: "lg:" + r.Name, Name: r.Name}, nil
}

func (r *pendingLogGroupIn) Delete(
	_ context.Context, _ any, _ Prior[pendingLogGroupIn, *pendingLogGroupOut, any],
) error {
	return nil
}

type pendingSecretLookupIn struct {
	Key string `ub:"key"`
}

type pendingSecretLookupOut struct {
	Secret string `ub:"secret"`
}

func (d *pendingSecretLookupIn) Read(_ context.Context, _ any) (*pendingSecretLookupOut, error) {
	return &pendingSecretLookupOut{Secret: "tok-" + d.Key}, nil
}

func pendingForEachLibraries() map[string]*Library {
	return map[string]*Library{
		"core": {
			Name: "core",
			Resources: map[string]ResourceRegistration{
				"cluster": MakeResource[pendingClusterIn, *pendingClusterOut, any](
					testResourceDefinition[pendingClusterIn, *pendingClusterOut, any](),
				),
				"log-group": MakeResource[pendingLogGroupIn, *pendingLogGroupOut, any](
					testResourceDefinition[pendingLogGroupIn, *pendingLogGroupOut, any](),
				),
			},
		},
	}
}

func TestForEachPendingValuesInCompositeLocalMap(t *testing.T) {
	libs := pendingForEachLibraries()
	obsBody := `
inputs: {
  cluster-name: { type: string }
  retention:    { type: integer, default: 7 }
}
locals: {
  log-groups: {
    application: $'/aws/containerinsights/{{ input.cluster-name }}/application'
    dataplane:   $'/aws/containerinsights/{{ input.cluster-name }}/dataplane'
    host:        $'/aws/containerinsights/{{ input.cluster-name }}/host'
    performance: $'/aws/containerinsights/{{ input.cluster-name }}/performance'
  }
}
resources: {
  log-groups: core.log-group {
    @for-each: local.log-groups
    name:      @each.value
  }
}
outputs: {
  application-log-group: { value: local.log-groups.application }
}
`
	obs := syntaxResourceComposite(t, "observability", obsBody)
	obs.Libraries = map[string]*Library{"core": libs["core"]}
	libs["cw"] = &Library{
		Name:               "cw",
		ResourceComposites: map[string]*CompositeType{"observability": obs},
	}

	rootSrc := `
resources: {
  cluster: core.cluster { base: 'prod' }
  obs: cw.observability {
    cluster-name: resource.cluster.name
  }
}
outputs: {
  app-log-group: { value: resource.obs.application-log-group }
}
`
	info := state.FactoryInfo{Name: "obs-test", Version: "v0", ContentRevision: "c0"}
	exec := planTestExecutor(t, rootSrc, libs, newStateStore(t), info)

	plan, err := exec.Plan(t.Context())
	require.NoError(t, err)

	for _, key := range []string{"application", "dataplane", "host", "performance"} {
		addr := "resource.obs/resource.log-groups['" + key + "']"
		step := findStep(t, plan, addr)
		require.NotNil(t, step, addr)
		assert.Equal(t, DecisionCreate, step.Decision, addr)
		assert.Equal(t, PendingValue{Refs: []string{"input.cluster-name"}}, step.Inputs["name"], addr)
		assert.Equal(t, []string{"input.cluster-name"}, step.UnresolvedInputs["name"], addr)
	}

	res, err := planAndApplyExisting(exec, plan)
	require.NoError(t, err)
	assert.Equal(t, "/aws/containerinsights/prod-live/application", res.Outputs["app-log-group"])

	snap, err := state.ReadSnapshot(t.Context(), exec.Store, res.WrittenRev)
	require.NoError(t, err)
	for _, key := range []string{"application", "dataplane", "host", "performance"} {
		addr := "resource.obs/resource.log-groups['" + key + "']"
		entry := findEntry(t, snap, addr)
		require.NotNil(t, entry, addr)
		wantName := "/aws/containerinsights/prod-live/" + key
		assert.Equal(t, wantName, entry.Inputs["name"], addr)
		assert.Equal(t, wantName, entry.Outputs["name"], addr)
	}

	secondPlan, err := exec.Plan(t.Context())
	require.NoError(t, err)
	for _, step := range secondPlan.Steps {
		if step.Kind == NodeResource && !step.Composite {
			assert.Equal(t, DecisionNoOp, step.Decision, step.Address)
		}
	}
}

func TestForEachPendingValuesAcrossPatterns(t *testing.T) {
	t.Run("mixed pending and static values, merge, and length condition", func(t *testing.T) {
		libs := pendingForEachLibraries()
		src := `
locals: {
  partial: {
    dynamic: resource.cluster.name
    static:  'fixed'
  }
  merged: @core.merge({ a: resource.cluster.id }, { b: 'fixed-b' })
  gated:  if @core.length(local.partial) > 0 then { only: resource.cluster.id } else {}
}
resources: {
  cluster: core.cluster { base: 'alpha' }
  mixed: core.log-group {
    @for-each: local.partial
    name:      @each.value
    tag:       @each.key
  }
  from-merge: core.log-group {
    @for-each: local.merged
    name:      @each.value
  }
  from-gated: core.log-group {
    @for-each: local.gated
    name:      @each.value
  }
}
`
		info := state.FactoryInfo{Name: "patterns", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, src, libs, newStateStore(t), info)

		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)

		dynStep := findStep(t, plan, "resource.mixed['dynamic']")
		require.NotNil(t, dynStep)
		assert.Equal(t, PendingValue{Refs: []string{"resource.cluster.name"}}, dynStep.Inputs["name"])
		assert.Equal(t, "dynamic", dynStep.Inputs["tag"])

		statStep := findStep(t, plan, "resource.mixed['static']")
		require.NotNil(t, statStep)
		assert.Equal(t, "fixed", statStep.Inputs["name"])
		assert.Empty(t, statStep.UnresolvedInputs)

		mergeA := findStep(t, plan, "resource.from-merge['a']")
		require.NotNil(t, mergeA)
		assert.Equal(t, PendingValue{Refs: []string{"resource.cluster.id"}}, mergeA.Inputs["name"])

		mergeB := findStep(t, plan, "resource.from-merge['b']")
		require.NotNil(t, mergeB)
		assert.Equal(t, "fixed-b", mergeB.Inputs["name"])

		gated := findStep(t, plan, "resource.from-gated['only']")
		require.NotNil(t, gated)
		assert.Equal(t, PendingValue{Refs: []string{"resource.cluster.id"}}, gated.Inputs["name"])

		res, err := planAndApplyExisting(exec, plan)
		require.NoError(t, err)

		snap, err := state.ReadSnapshot(t.Context(), exec.Store, res.WrittenRev)
		require.NoError(t, err)
		assert.Equal(t, "alpha-live", findEntry(t, snap, "resource.mixed['dynamic']").Inputs["name"])
		assert.Equal(t, "fixed", findEntry(t, snap, "resource.mixed['static']").Inputs["name"])
		assert.Equal(t, "id-alpha", findEntry(t, snap, "resource.from-merge['a']").Inputs["name"])
		assert.Equal(t, "fixed-b", findEntry(t, snap, "resource.from-merge['b']").Inputs["name"])
		assert.Equal(t, "id-alpha", findEntry(t, snap, "resource.from-gated['only']").Inputs["name"])
	})

	t.Run("iterate directly over upstream repeated resource", func(t *testing.T) {
		libs := pendingForEachLibraries()
		src := `
resources: {
  upstream: core.cluster {
    @for-each: { one: 'a', two: 'b' }
    base:      @each.value
  }
  downstream: core.log-group {
    @for-each: resource.upstream
    name:      @each.value.id
    tag:       @each.value['name']
  }
}
`
		info := state.FactoryInfo{Name: "iter-res", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, src, libs, newStateStore(t), info)

		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)

		stepOne := findStep(t, plan, "resource.downstream['one']")
		require.NotNil(t, stepOne)
		assert.Equal(
			t, PendingValue{Refs: []string{"resource.upstream['one'].id"}}, stepOne.Inputs["name"],
		)
		assert.Equal(
			t, PendingValue{Refs: []string{"resource.upstream['one'].name"}}, stepOne.Inputs["tag"],
		)

		res, err := planAndApplyExisting(exec, plan)
		require.NoError(t, err)

		snap, err := state.ReadSnapshot(t.Context(), exec.Store, res.WrittenRev)
		require.NoError(t, err)
		assert.Equal(t, "id-a", findEntry(t, snap, "resource.downstream['one']").Inputs["name"])
		assert.Equal(t, "a-live", findEntry(t, snap, "resource.downstream['one']").Inputs["tag"])
		assert.Equal(t, "id-b", findEntry(t, snap, "resource.downstream['two']").Inputs["name"])
		assert.Equal(t, "b-live", findEntry(t, snap, "resource.downstream['two']").Inputs["tag"])
	})

	t.Run("for-each composite with pending map values", func(t *testing.T) {
		libs := pendingForEachLibraries()
		boxBody := `
inputs: {
  name: { type: string }
  tag:  { type: string }
}
resources: {
  lg: core.log-group { name: input.name, tag: input.tag }
}
outputs: {
  id: { value: resource.lg.id }
}
`
		box := syntaxResourceComposite(t, "box", boxBody)
		box.Libraries = map[string]*Library{"core": libs["core"]}
		libs["w"] = &Library{
			Name:               "w",
			ResourceComposites: map[string]*CompositeType{"box": box},
		}
		src := `
resources: {
  cluster: core.cluster { base: 'beta' }
  boxes: w.box {
    @for-each: {
      dyn:  { name: resource.cluster.name, tag: 't1' }
      stat: { name: 'static-name',         tag: 't2' }
    }
    name: @each.value.name
    tag:  @each.value.tag
  }
}
outputs: {
  dyn-id:  { value: resource.boxes['dyn'].id }
  stat-id: { value: resource.boxes['stat'].id }
}
`
		info := state.FactoryInfo{Name: "comp-fe", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, src, libs, newStateStore(t), info)

		plan, err := exec.Plan(t.Context())
		require.NoError(t, err)

		dynLeaf := findStep(t, plan, "resource.boxes['dyn']/resource.lg")
		require.NotNil(t, dynLeaf)
		assert.Equal(t, PendingValue{Refs: []string{"input.name"}}, dynLeaf.Inputs["name"])
		assert.Equal(t, "t1", dynLeaf.Inputs["tag"])

		statLeaf := findStep(t, plan, "resource.boxes['stat']/resource.lg")
		require.NotNil(t, statLeaf)
		assert.Equal(t, "static-name", statLeaf.Inputs["name"])
		assert.Equal(t, "t2", statLeaf.Inputs["tag"])

		res, err := planAndApplyExisting(exec, plan)
		require.NoError(t, err)
		assert.Equal(t, "lg:beta-live", res.Outputs["dyn-id"])
		assert.Equal(t, "lg:static-name", res.Outputs["stat-id"])
	})
}

func TestForEachRejectsUnknownKeysAndEnforcesApplyStrictness(t *testing.T) {
	t.Run("unknown keys fail at plan time", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
		}{
			{
				name: "pending whole map",
				src: `
resources: {
  cluster: core.cluster { base: 'x' }
  lg: core.log-group {
    @for-each: resource.cluster.unknown-map
    name:      @each.key
  }
}
`,
			},
			{
				name: "merged map with pending keys",
				src: `
resources: {
  cluster: core.cluster { base: 'x' }
  lg: core.log-group {
    @for-each: @core.merge(resource.cluster.unknown-map, { fixed: 'ok' })
    name:      @each.key
  }
}
`,
			},
			{
				name: "comprehension with pending key",
				src: `
resources: {
  cluster: core.cluster { base: 'x' }
  lg: core.log-group {
    @for-each: {for k, v in { a: '1' } : resource.cluster.name => v}
    name:      @each.value
  }
}
`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				libs := pendingForEachLibraries()
				info := state.FactoryInfo{Name: "unknown-keys", Version: "v0", ContentRevision: "c0"}
				exec := planTestExecutor(t, tc.src, libs, newStateStore(t), info)
				_, err := exec.Plan(t.Context())
				require.Error(t, err)
				assert.ErrorContains(t, err, "@for-each")
				assert.ErrorIs(t, err, ErrEvalNotFound)
			})
		}
	})

	t.Run("nonpersistent value in for-each map value is rejected", func(t *testing.T) {
		libs := pendingForEachLibraries()
		libs["auth"] = &Library{
			Name: "auth",
			DataSources: map[string]DataSourceRegistration{
				"lookup": MakeDataSource[pendingSecretLookupIn, *pendingSecretLookupOut, any](),
			},
		}
		src := `
data-sources: {
  session: auth.lookup { @persist: false, key: 'k' }
}
resources: {
  lg: core.log-group {
    @for-each: { a: data-source.session.secret }
    name:      @each.key
  }
}
`
		info := state.FactoryInfo{Name: "np-val", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, src, libs, newStateStore(t), info)
		_, err := exec.Plan(t.Context())
		require.Error(t, err)
		assert.ErrorContains(t, err, "nonpersistent data source values cannot be used here")
	})

	t.Run("apply mode rejects unresolved for-each map values", func(t *testing.T) {
		expr, err := lang.ParseExpr("fe", []byte("{ a: resource.cluster.name }"))
		require.NoError(t, err)
		scope := &EvalContext{}
		rs := &runState{applying: true}
		_, err = forEachInstancesFor(rs, "resource.lg", expr, scope)
		require.ErrorIs(t, err, ErrEvalNotFound)
	})
}

func TestPriorStateForEachRetainsKnownKeysWhenSiblingIsPending(t *testing.T) {
	libs := pendingForEachLibraries()
	boxBody := `
inputs: {
  name: { type: string }
}
resources: {
  lg: core.log-group { name: input.name }
}
`
	box := syntaxResourceComposite(t, "box", boxBody)
	box.Libraries = map[string]*Library{"core": libs["core"]}
	libs["w"] = &Library{
		Name:               "w",
		ResourceComposites: map[string]*CompositeType{"box": box},
	}

	src := `
resources: {
  existing: core.cluster { base: 'old' }
  brand-new: core.cluster { base: 'new' }
  boxes: w.box {
    @for-each: {
      old: resource.existing.name
      new: resource.brand-new.name
    }
    name: @each.value
  }
}
`
	info := state.FactoryInfo{Name: "prior-fe", Version: "v0", ContentRevision: "c0"}
	exec := planTestExecutor(t, src, libs, newStateStore(t), info)

	snap := state.NewSnapshot(info, "default")
	snap.Entries = []*state.Entry{
		{
			Address:  "resource.existing",
			Category: string(NodeResource),
			Binding:  &state.Binding{Alias: "core", Export: "cluster"},
			Inputs:   map[string]any{"base": "old"},
			Outputs:  map[string]any{"name": "old-live", "id": "id-old"},
		},
		{
			Address:   "resource.boxes['old']",
			Composite: true,
			Category:  string(NodeResource),
			Binding:   &state.Binding{Alias: "w", Export: "box"},
			Inputs:    map[string]any{"name": "stale-saved"},
		},
	}

	op := newOperationContext(t.Context())
	defer op.finish()
	priorRS, err := exec.newStateScopes(op, snap, nil)
	require.NoError(t, err)

	scope, err := exec.ensureCompositeScope(priorRS, "resource.boxes['old']")
	require.NoError(t, err)
	assert.Equal(t, "old-live", scope.Inputs["name"])
}

func TestValidateCompositeConstraintsChecksKnownFieldsWithPendingSiblings(t *testing.T) {
	libs := pendingForEachLibraries()
	compBody := `
inputs: {
  cluster-name: { type: string }
  retention:    { type: integer }
}
constraints: [
  {
    kind:    predicate
    when:    true
    require: input.retention > 0
    message: 'retention must be positive'
  },
  {
    kind:    predicate
    when:    true
    require: input.cluster-name != ''
    message: 'cluster-name required'
  },
]
resources: {
  lg: core.log-group { name: input.cluster-name }
}
`
	comp := syntaxResourceComposite(t, "obs", compBody)
	comp.Libraries = map[string]*Library{"core": libs["core"]}
	libs["cw"] = &Library{
		Name:               "cw",
		ResourceComposites: map[string]*CompositeType{"obs": comp},
	}

	t.Run("plain composite catches known violation alongside pending arg", func(t *testing.T) {
		src := `
resources: {
  cluster: core.cluster { base: 'prod' }
  obs: cw.obs {
    cluster-name: resource.cluster.name
    retention:    0
  }
}
`
		info := state.FactoryInfo{Name: "val-plain", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, src, libs, newStateStore(t), info)
		err := exec.ValidateCompositeConstraints()
		require.Error(t, err)
		assert.ErrorContains(t, err, "retention must be positive")
	})

	t.Run("for-each composite catches known violations alongside pending values", func(t *testing.T) {
		src := `
resources: {
  cluster: core.cluster { base: 'prod' }
  obs: cw.obs {
    @for-each: {
      a: { name: resource.cluster.name, retention: 0 }
      b: { name: '',                    retention: 14 }
    }
    cluster-name: @each.value.name
    retention:    @each.value.retention
  }
}
`
		info := state.FactoryInfo{Name: "val-fe", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, src, libs, newStateStore(t), info)
		err := exec.ValidateCompositeConstraints()
		require.Error(t, err)
		assert.ErrorContains(t, err, "retention must be positive")
		assert.ErrorContains(t, err, "cluster-name required")
	})

	t.Run("valid known inputs with pending sibling pass pre-plan validation", func(t *testing.T) {
		src := `
resources: {
  cluster: core.cluster { base: 'prod' }
  obs: cw.obs {
    @for-each: { a: resource.cluster.name, b: 'static' }
    cluster-name: @each.value
    retention:    14
  }
}
`
		info := state.FactoryInfo{Name: "val-ok", Version: "v0", ContentRevision: "c0"}
		exec := planTestExecutor(t, src, libs, newStateStore(t), info)
		require.NoError(t, exec.ValidateCompositeConstraints())
	})
}
