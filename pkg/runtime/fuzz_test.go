package runtime

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"

	"github.com/cloudboss/unobin/internal/fuzzgen"
	localencrypt "github.com/cloudboss/unobin/pkg/encrypters/local"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/sdk/state"
	localstate "github.com/cloudboss/unobin/pkg/state/local"
	"github.com/cloudboss/unobin/pkg/stateref"
)

func enableRethrowCorePanics(t testing.TB) {
	t.Helper()
	prev := rethrowCorePanics.Swap(true)
	t.Cleanup(func() { rethrowCorePanics.Store(prev) })
}

func assertNoRuntimePanicError(t *testing.T, err error) {
	t.Helper()
	if pe, ok := errors.AsType[*PanicError](err); ok {
		t.Fatalf("recovered runtime panic during %s: %v\n%s", pe.Op, pe.Value, pe.Stack)
	}
}

func FuzzRuntimeEvalAndBuiltins(f *testing.F) {
	seeds := []string{
		"1 + 2 * 3",
		"9223372036854775807 + 1",
		"-9223372036854775808 - 1",
		"@core.sum([1, 2, 3.5])",
		"@core.sum([input.big, input.big])",
		"input.big + input.big",
		"(input.big + input.big) - (input.big + input.big)",
		"@core.join(',', ['a', 'b'])",
		"@core.to-json({ a: 1, b: [true, null] })",
		"@core.from-json('{\"a\":1}')",
		"@core.from-yaml('a: [1, 2]')",
		"@core.b64-decode(@core.b64-encode('hello'))",
		"@core.is-unique([1, 1.0, 'a'])",
		"@core.has-item([1, 2], 2.0)",
		"@core.merge({ a: 1 }, { b: 2 })",
		"@core.remainder(-9223372036854775808, -1)",
		"$'v={{ input.x }}'",
		"if input.flag then input.x else input.pending",
		"[for x in [1, 2, 3] : x * 2]",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 2<<10 {
			return
		}
		if strings.Contains(string(src), "@core.range") {
			return
		}
		enableRethrowCorePanics(t)

		expr, err := lang.ParseExpr("fuzz.ub", src)
		if err != nil {
			return
		}
		ec := &EvalContext{
			Inputs: map[string]any{
				"x":       int64(7),
				"neg":     math.Copysign(0, -1),
				"big":     math.MaxFloat64,
				"flag":    true,
				"s":       "hello",
				"pending": PendingValue{Refs: []string{"resource.a"}},
			},
		}
		val, err := evaluate(expr, ec)
		assertNoRuntimePanicError(t, err)
		if err != nil || val == nil {
			return
		}
		if disp, err := val.display(); err == nil {
			assertFiniteRuntimeValue(t, disp)
		}
	})
}

func assertFiniteRuntimeValue(t *testing.T, v any) {
	t.Helper()
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			t.Fatalf("runtime evaluator produced non-finite float64: %v", x)
		}
	case []any:
		for _, item := range x {
			assertFiniteRuntimeValue(t, item)
		}
	case map[string]any:
		for _, item := range x {
			assertFiniteRuntimeValue(t, item)
		}
	}
}

func FuzzValueAlgebraAndPlanDecode(f *testing.F) {
	f.Add([]byte(`{"format-version":3,"factory":{"name":"a","version":"v1","content-revision":"r1"},"stack":"dev","steps":[]}`))
	f.Add([]byte(`{}`))
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10})

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 32<<10 {
			return
		}
		enableRethrowCorePanics(t)

		if pf, err := DecodePlan(raw); err == nil {
			assertNoRuntimePanicError(t, err)
			_ = pf.validateResourceSteps(nil)
		}

		cur := fuzzgen.New(raw)
		a := buildRuntimeValue(cur, 3)
		b := buildRuntimeValue(cur, 3)

		if !evalEq(a, a) {
			t.Fatalf("evalEq not reflexive for %#v", a)
		}
		if evalEq(a, b) != evalEq(b, a) {
			t.Fatalf("evalEq not symmetric for %#v and %#v", a, b)
		}
		cloned := cloneValue(a)
		if !evalEq(a, cloned) {
			t.Fatalf("cloneValue not equal to original: %#v vs %#v", a, cloned)
		}
		if m, ok := cloned.(map[string]any); ok {
			m["__fuzz_mutated__"] = int64(1)
			if orig, ok := a.(map[string]any); ok {
				if _, leaked := orig["__fuzz_mutated__"]; leaked {
					t.Fatalf("cloneValue aliased map")
				}
			}
		}
	})
}

func buildRuntimeValue(cur *fuzzgen.Cursor, depth int) any {
	kind := cur.Intn(7)
	if depth <= 0 && kind >= 5 {
		kind = cur.Intn(5)
	}
	switch kind {
	case 0:
		return nil
	case 1:
		return cur.Bool()
	case 2:
		return cur.Int64()
	case 3:
		v := cur.Float64()
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return math.Copysign(0, -1)
		}
		return v
	case 4:
		return cur.Ident(8)
	case 5:
		n := cur.Count(4)
		out := make([]any, n)
		for i := range n {
			out[i] = buildRuntimeValue(cur, depth-1)
		}
		return out
	default:
		n := cur.Count(4)
		out := make(map[string]any, n)
		for range n {
			out[cur.Ident(6)] = buildRuntimeValue(cur, depth-1)
		}
		return out
	}
}

func FuzzApplyEntryMoves(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	f.Add([]byte{2, 0, 1, 1, 2, 2, 0})

	addrs := []string{
		"resource.a",
		"resource.b",
		"resource.c",
		"resource.d",
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		enableRethrowCorePanics(t)
		cur := fuzzgen.New(raw)

		snap := state.NewSnapshot(state.FactoryInfo{
			Name: "fuzz", Version: "v1", ContentRevision: "r1",
		}, "dev")
		for _, addr := range addrs {
			if cur.Bool() {
				snap.Entries = append(snap.Entries, &state.Entry{
					Address:  addr,
					Category: "resource",
					Binding: &state.Binding{
						Alias:       "lib",
						LibraryPath: "example.com/lib",
						Export:      "item",
					},
					Inputs:  map[string]any{"name": addr},
					Outputs: map[string]any{"id": "id-" + addr},
				})
			}
		}

		nMoves := cur.Count(4)
		specs := make([]EntryMoveSpec, 0, nMoves)
		for range nMoves {
			fromStr := fuzzgen.Pick(cur, addrs)
			toStr := fuzzgen.Pick(cur, addrs)
			fromRef, err1 := stateref.Parse(fromStr)
			toRef, err2 := stateref.Parse(toStr)
			if err1 != nil || err2 != nil {
				continue
			}
			specs = append(specs, EntryMoveSpec{From: fromRef, To: toRef})
		}

		origCount := len(snap.Entries)
		mode := EntryMoveStrict
		if cur.Bool() {
			mode = EntryMoveIdempotent
		}
		out, _, err := ApplyEntryMoves(snap, nil, nil, specs, mode)
		assertNoRuntimePanicError(t, err)
		if err != nil {
			return
		}
		if err := out.Validate(); err != nil {
			t.Fatalf("ApplyEntryMoves produced invalid snapshot: %v", err)
		}
		if len(out.Entries) != origCount {
			t.Fatalf("ApplyEntryMoves changed entry count: %d -> %d", origCount, len(out.Entries))
		}
		if len(snap.Entries) != origCount {
			t.Fatalf("ApplyEntryMoves mutated input snapshot")
		}
		if mode == EntryMoveIdempotent {
			out2, res2, err2 := ApplyEntryMoves(out, nil, nil, specs, EntryMoveIdempotent)
			assertNoRuntimePanicError(t, err2)
			if err2 != nil {
				t.Fatalf("idempotent re-apply failed: %v", err2)
			}
			if len(res2) != 0 {
				t.Fatalf("idempotent re-apply moved %d entries", len(res2))
			}
			if len(out2.Entries) != origCount {
				t.Fatalf("idempotent re-apply changed entry count")
			}
		}
	})
}

type fuzzCloudWorld struct {
	mu      sync.Mutex
	nextID  int
	objects map[string]fuzzCloudObj
	failOp  string
}

type fuzzCloudObj struct {
	Name string
	Size int64
}

type fuzzCloudResource struct {
	Name  string `ub:"name"`
	Size  int64  `ub:"size"`
	world *fuzzCloudWorld
}

type fuzzCloudOutput struct {
	ID   string `ub:"id"`
	Name string `ub:"name"`
	Size int64  `ub:"size"`
}

func (r *fuzzCloudResource) Create(context.Context, any) (*fuzzCloudOutput, error) {
	r.world.mu.Lock()
	defer r.world.mu.Unlock()
	if r.world.failOp == "create" {
		return nil, errors.New("injected create failure")
	}
	r.world.nextID++
	id := fmt.Sprintf("obj-%d", r.world.nextID)
	r.world.objects[id] = fuzzCloudObj{Name: r.Name, Size: r.Size}
	return &fuzzCloudOutput{ID: id, Name: r.Name, Size: r.Size}, nil
}

func (r *fuzzCloudResource) Read(
	_ context.Context, _ any, prior Prior[fuzzCloudResource, *fuzzCloudOutput, any],
) (*fuzzCloudOutput, error) {
	r.world.mu.Lock()
	defer r.world.mu.Unlock()
	obj, ok := r.world.objects[prior.Outputs.ID]
	if !ok {
		return nil, ErrNotFound
	}
	return &fuzzCloudOutput{ID: prior.Outputs.ID, Name: obj.Name, Size: obj.Size}, nil
}

func (r *fuzzCloudResource) Update(
	_ context.Context, _ any, prior Prior[fuzzCloudResource, *fuzzCloudOutput, any],
) (*fuzzCloudOutput, error) {
	r.world.mu.Lock()
	defer r.world.mu.Unlock()
	if r.world.failOp == "update" {
		return nil, errors.New("injected update failure")
	}
	r.world.objects[prior.Outputs.ID] = fuzzCloudObj{Name: r.Name, Size: r.Size}
	return &fuzzCloudOutput{ID: prior.Outputs.ID, Name: r.Name, Size: r.Size}, nil
}

func (r *fuzzCloudResource) Delete(
	_ context.Context, _ any, prior Prior[fuzzCloudResource, *fuzzCloudOutput, any],
) error {
	r.world.mu.Lock()
	defer r.world.mu.Unlock()
	delete(r.world.objects, prior.Outputs.ID)
	return nil
}

const fuzzLifecycleFactory = `factory: {
  inputs: {
    name: { type: string }
    size: { type: integer }
  }
  resources: {
    a: mock.box {
      name: input.name
      size: input.size
    }
    b: mock.box {
      name: $'child-{{ resource.a.id }}'
      size: input.size + 1
    }
  }
  outputs: {
    a-id: { value: resource.a.id }
    b-id: { value: resource.b.id }
  }
}
`

func FuzzExecutorLifecycleStateMachine(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 0, 1})
	f.Add([]byte{0, 4, 0, 2, 0, 3, 0, 5})

	f.Fuzz(func(t *testing.T, raw []byte) {
		enableRethrowCorePanics(t)
		cur := fuzzgen.New(raw)

		world := &fuzzCloudWorld{objects: map[string]fuzzCloudObj{}}
		libs := map[string]*Library{
			"mock": {
				Name: "mock",
				Resources: map[string]ResourceRegistration{
					"box": MakeResourceWith[fuzzCloudResource, *fuzzCloudOutput, any](
						testResourceDefinition[fuzzCloudResource, *fuzzCloudOutput, any](),
						func() *fuzzCloudResource { return &fuzzCloudResource{world: world} },
					),
				},
			},
		}

		parsed, err := syntax.ParseSource("factory.ub", []byte(fuzzLifecycleFactory))
		if err != nil {
			t.Fatalf("parse lifecycle factory: %v", err)
		}
		dag := BuildSyntaxDAG(parsed.Factory.Body, libs)
		store, err := localstate.NewStore(t.TempDir(), "fuzz", "dev", localencrypt.Noop{})
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		info := state.FactoryInfo{Name: "fuzz", Version: "v1", ContentRevision: "r1"}

		curName := "alpha"
		curSize := int64(1)
		makeExec := func(destroy bool) *Executor {
			return &Executor{
				DAG:          dag,
				SyntaxSource: &parsed.Factory.Body,
				Libraries:    libs,
				Store:        store,
				Factory:      info,
				Inputs:       map[string]any{"name": curName, "size": curSize},
				Parallelism:  1 + cur.Intn(2),
				Destroy:      destroy,
			}
		}

		for range cur.Count(6) {
			op := cur.Intn(6)
			switch op {
			case 0: // apply current desired inputs and assert post-apply no-op re-plan
				world.mu.Lock()
				world.failOp = ""
				world.mu.Unlock()
				if cur.Bool() {
					curName = cur.Ident(6)
				}
				curSize = int64(1 + cur.Intn(10))
				_, err := planAndApply(makeExec(false))
				assertNoRuntimePanicError(t, err)
				if err != nil {
					t.Fatalf("planAndApply failed: %v", err)
				}
				replan, err := makeExec(false).Plan(context.Background())
				assertNoRuntimePanicError(t, err)
				if err != nil {
					t.Fatalf("re-plan failed: %v", err)
				}
				for _, step := range replan.Steps {
					if stepMutates(step) {
						t.Fatalf("post-apply re-plan not a no-op: %s has decision %s",
							step.Address, step.Decision)
					}
				}
			case 1: // inject external drift
				world.mu.Lock()
				for id, obj := range world.objects {
					obj.Size += 99
					world.objects[id] = obj
				}
				world.mu.Unlock()
			case 2: // inject external deletion
				world.mu.Lock()
				for id := range world.objects {
					delete(world.objects, id)
					break
				}
				world.mu.Unlock()
			case 3: // refresh
				_, err := makeExec(false).Refresh(context.Background())
				assertNoRuntimePanicError(t, err)
				if err != nil {
					t.Fatalf("Refresh failed: %v", err)
				}
			case 4: // inject failure then recover
				world.mu.Lock()
				world.failOp = fuzzgen.Pick(cur, []string{"create", "update"})
				world.mu.Unlock()
				curSize++
				_, err := planAndApply(makeExec(false))
				assertNoRuntimePanicError(t, err)
				world.mu.Lock()
				world.failOp = ""
				world.mu.Unlock()
				if snap, sErr := store.Current(context.Background()); sErr == nil && snap != nil {
					if vErr := snap.Validate(); vErr != nil {
						t.Fatalf("snapshot invalid after failed apply: %v", vErr)
					}
				}
			case 5: // destroy and verify empty cloud + empty state
				world.mu.Lock()
				world.failOp = ""
				world.mu.Unlock()
				_, err := planAndApply(makeExec(true))
				assertNoRuntimePanicError(t, err)
				if err != nil {
					t.Fatalf("destroy failed: %v", err)
				}
				world.mu.Lock()
				remaining := len(world.objects)
				world.mu.Unlock()
				if remaining != 0 {
					t.Fatalf("destroy left %d cloud objects", remaining)
				}
				snap, err := store.Current(context.Background())
				if err != nil {
					t.Fatalf("store.Current after destroy: %v", err)
				}
				if snap != nil && len(snap.Entries) != 0 {
					t.Fatalf("destroy left %d state entries", len(snap.Entries))
				}
			}
		}
	})
}
