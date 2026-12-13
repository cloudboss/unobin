package codegen

import (
	"bytes"
	"go/format"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"

	"github.com/cloudboss/unobin/internal/fuzzgen"
	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
)

func FuzzCodegenFactory(f *testing.F) {
	ubtest.SeedFuzz(f, 8<<10, "testdata/ub")
	f.Add([]byte("factory: {\n  inputs: { name: { type: string, default: 'hi' } }\n  outputs: { out: input.name }\n}\n"))

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 8<<10 {
			return
		}
		file, err := syntax.ParseSource("factory.ub", src)
		if err != nil || file.Factory == nil {
			return
		}
		if errs := syntax.ValidateFile(file); errs.Len() > 0 {
			return
		}

		in := Input{
			FactoryName: "fuzzfactory",
			FactoryBody: file.Factory.Body,
		}
		out1, err := Generate(in)
		if err != nil {
			return
		}
		out2, err := Generate(in)
		if err != nil {
			t.Fatalf("second Generate failed: %v", err)
		}
		if !bytes.Equal(out1, out2) {
			t.Fatalf("Generate output is nondeterministic")
		}
		fset := token.NewFileSet()
		if _, err := parser.ParseFile(fset, "main.go", out1, parser.AllErrors); err != nil {
			t.Fatalf("Generate emitted invalid Go: %v\n%s", err, out1)
		}
		formatted, err := format.Source(out1)
		if err != nil {
			t.Fatalf("format.Source failed on Generate output: %v", err)
		}
		if !bytes.Equal(out1, formatted) {
			t.Fatalf("Generate output is not gofmt-canonical")
		}
	})
}

func FuzzCodegenAdversarial(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	f.Add([]byte{2, 4, 'm', 'a', 'i', 'n', 1, '_'})

	f.Fuzz(func(t *testing.T, raw []byte) {
		cur := fuzzgen.New(raw)

		ids := newUBPackageIDs()
		seenIDs := map[string]bool{}
		for range cur.Count(6) {
			alias := cur.String(12)
			key := cur.String(16)
			id := ids.ID(alias, key)
			if !token.IsIdentifier(id) || id == "_" || id == "main" {
				t.Fatalf("ubPackageIDs.ID(%q, %q) = %q is invalid package id", alias, key, id)
			}
			if seenIDs[id] {
				continue
			}
			seenIDs[id] = true
			filename := ubPackageFilename(id)
			if strings.HasPrefix(filename, "_") || strings.HasSuffix(filename, "_test.go") {
				t.Fatalf("ubPackageFilename(%q) = %q is ignored by Go builds", id, filename)
			}
		}

		exprSrc := cur.String(64)
		if expr, err := lang.ParseExpr("fuzz.ub", []byte(exprSrc)); err == nil {
			code, err := EncodeNode(expr)
			if err != nil {
				t.Fatalf("EncodeNode failed on valid AST: %v", err)
			}
			if _, err := parser.ParseExpr(code); err != nil {
				t.Fatalf("EncodeNode emitted invalid Go expr: %v\ncode=%s", err, code)
			}
		}

		modBytes, err := renderGoMod(
			"example.com/fuzz",
			"1.27.5",
			"v0.1.0",
			map[string]string{"example.com/dep": "v1.0.0"},
			map[string]string{"example.com/dep": "./dep"},
		)
		if err != nil {
			t.Fatalf("renderGoMod failed: %v", err)
		}
		if _, err := modfile.Parse("go.mod", modBytes, nil); err != nil {
			t.Fatalf("renderGoMod emitted invalid go.mod: %v\n%s", err, modBytes)
		}
	})
}
