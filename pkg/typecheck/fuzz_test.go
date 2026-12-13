package typecheck

import (
	"maps"
	"testing"

	"github.com/cloudboss/unobin/internal/fuzzgen"
	"github.com/cloudboss/unobin/pkg/lang"
)

func FuzzTypeAlgebra(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	f.Add([]byte{7, 8, 9, 10, 11, 12, 13, 14, 15, 0, 1, 2})

	f.Fuzz(func(t *testing.T, raw []byte) {
		cur := fuzzgen.New(raw)
		a := buildFuzzType(cur, 3)
		b := buildFuzzType(cur, 3)

		_ = a.String()
		_ = b.String()

		if !a.Equal(a) {
			t.Fatalf("Type.Equal not reflexive for %s", a)
		}
		if a.Equal(b) != b.Equal(a) {
			t.Fatalf("Type.Equal not symmetric for %s and %s", a, b)
		}
		opt := TOptional(a)
		if !TOptional(opt).Equal(opt) {
			t.Fatalf("TOptional not idempotent for %s", a)
		}
		if a.Kind != Unknown && a.Kind != Union {
			if !Assignable(opt, a) {
				t.Fatalf("Assignable(optional(%s), %s) = false", a, a)
			}
			if !Assignable(opt, TNull()) {
				t.Fatalf("Assignable(optional(%s), null) = false", a)
			}
			if !Assignable(TOpaque(), a) {
				t.Fatalf("Assignable(opaque, %s) = false", a)
			}
		}

		j1, ok1 := join(a, b)
		j2, ok2 := join(b, a)
		if ok1 != ok2 {
			t.Fatalf("join(%s, %s) ok=%v != join(%s, %s) ok=%v", a, b, ok1, b, a, ok2)
		}
		if ok1 {
			if !j1.Equal(j2) {
				t.Fatalf("join not commutative: join(%s,%s)=%s vs %s", a, b, j1, j2)
			}
			if !a.ContainsUnknown() && !b.ContainsUnknown() &&
				a.Kind != Union && b.Kind != Union {
				if !Assignable(j1, a) || !Assignable(j1, b) {
					t.Fatalf("join(%s, %s) = %s is not an upper bound", a, b, j1)
				}
			}
		}

		merged := MergeShallow([]Type{a, b})
		if merged.Kind == Object {
			seen := make(map[string]bool, len(merged.Fields))
			for _, field := range merged.Fields {
				if seen[field.Name] {
					t.Fatalf("MergeShallow emitted duplicate field %q", field.Name)
				}
				seen[field.Name] = true
			}
		}
	})
}

func FuzzInferAndNarrowing(f *testing.F) {
	seeds := []string{
		"input.x != null && input.x == 'a'",
		"input.x == null || input.x == 'a'",
		"!(input.x == null) && input.y != null",
		"input.obj?.nested ?? 'fallback'",
		"if input.x != null then input.x else 'default'",
		"[for item in input.items : item]",
		"{for k, v in input.labels : k: v}",
		"input.items[*]",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 4<<10 {
			return
		}
		expr, err := lang.ParseExpr("fuzz.ub", src)
		if err != nil {
			return
		}
		baseInputs := []ObjectField{
			{Name: "x", Type: TString(), Optional: true},
			{Name: "y", Type: TInteger(), Optional: true},
			{Name: "flag", Type: TBoolean()},
			{Name: "items", Type: TList(TString())},
			{Name: "labels", Type: TMap(TString())},
			{Name: "obj", Type: TObject([]ObjectField{
				{Name: "nested", Type: TString(), Optional: true},
			}), Optional: true},
		}
		for _, missingAsNull := range []bool{false, true} {
			parentNarrowed := map[string]Type{"input.keep": TString()}
			snapshot := maps.Clone(parentNarrowed)
			scope := &Scope{
				Inputs:        baseInputs,
				Narrowed:      parentNarrowed,
				MissingAsNull: missingAsNull,
			}
			errs := lang.NewErrorList(0)
			typ := Infer(expr, TUnknown(), scope, errs)
			_ = typ.String()
			_ = NarrowedWhere(scope, expr)
			if len(parentNarrowed) != len(snapshot) ||
				!parentNarrowed["input.keep"].Equal(snapshot["input.keep"]) {
				t.Fatalf("NarrowedWhere mutated parent Scope.Narrowed")
			}
		}
	})
}

func buildFuzzType(cur *fuzzgen.Cursor, depth int) Type {
	kind := cur.Intn(13)
	if depth <= 0 && kind >= 7 {
		kind = cur.Intn(7)
	}
	switch kind {
	case 0:
		return TString()
	case 1:
		return TInteger()
	case 2:
		return TNumber()
	case 3:
		return TBoolean()
	case 4:
		return TNull()
	case 5:
		return TOpaque()
	case 6:
		return TBytes()
	case 7:
		return TList(buildFuzzType(cur, depth-1))
	case 8:
		return TMap(buildFuzzType(cur, depth-1))
	case 9:
		return TOptional(buildFuzzType(cur, depth-1))
	case 10:
		n := cur.Count(3)
		elems := make([]Type, n)
		for i := range n {
			elems[i] = buildFuzzType(cur, depth-1)
		}
		return TTuple(elems)
	case 11:
		n := cur.Count(3)
		fields := make([]ObjectField, 0, n)
		seen := make(map[string]bool, n)
		for range n {
			name := cur.Ident(5)
			if seen[name] {
				continue
			}
			seen[name] = true
			fields = append(fields, ObjectField{
				Name:     name,
				Type:     buildFuzzType(cur, depth-1),
				Optional: cur.Bool(),
			})
		}
		if cur.Bool() {
			return TOpenObject(fields)
		}
		return TObject(fields)
	default:
		return TAssetPath()
	}
}
