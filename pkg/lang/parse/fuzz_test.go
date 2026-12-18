package parse

import (
	"strings"
	"testing"

	"github.com/cloudboss/unobin/internal/ubtest"
)

const maxParseFuzzBytes = 8 << 10

func FuzzParseSource(f *testing.F) {
	ubtest.SeedFuzz(f, maxParseFuzzBytes, "testdata/ub")
	f.Add([]byte(""))
	f.Add([]byte("# comment\n"))
	f.Add([]byte("a: 1\n"))
	f.Add([]byte("a: $'{{ 1 + 2 }}'\n"))
	f.Add([]byte("a: $'''|\n  {{ x }}\n  '''\n"))
	f.Add([]byte("a: '''>\n  hello\n  '''\n"))

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > maxParseFuzzBytes {
			return
		}
		file, err := ParseSource("fuzz.ub", src)
		if err != nil {
			return
		}
		if file == nil || file.Body == nil {
			t.Fatalf("ParseSource returned nil AST without error")
		}
		prevOffset := -1
		for _, cm := range file.Comments {
			if cm.S.Start.Offset < 0 || cm.S.Start.Offset > len(src) {
				t.Fatalf("comment start offset %d out of range [0,%d]", cm.S.Start.Offset, len(src))
			}
			if cm.S.End.Offset != 0 &&
				(cm.S.End.Offset < cm.S.Start.Offset || cm.S.End.Offset > len(src)) {
				t.Fatalf(
					"comment span [%d,%d] out of range [0,%d]",
					cm.S.Start.Offset, cm.S.End.Offset, len(src),
				)
			}
			if cm.S.Start.Offset <= prevOffset {
				t.Fatalf(
					"comments not strictly sorted: %d <= %d",
					cm.S.Start.Offset, prevOffset,
				)
			}
			prevOffset = cm.S.Start.Offset
		}
	})
}

func FuzzParseExpr(f *testing.F) {
	seeds := []string{
		"1",
		"-9223372036854775808",
		"1 + 2 * 3",
		"a?.b ?? c",
		"if a == null then 1 else 2",
		"[for x in xs if x > 0 : x * 2]",
		"{for k, v in m : k: v}",
		"xs[*].id",
		"@core.join(',', ['a', 'b'])",
		"$'hello {{ name }}'",
		"$'''|\n  {{ a.b }}\n  '''",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > maxParseFuzzBytes {
			return
		}
		expr, err := ParseExpr("fuzz.ub", src)
		if err != nil {
			return
		}
		if expr == nil {
			t.Fatalf("ParseExpr returned nil without error")
		}
	})
}

func FuzzParseType(f *testing.F) {
	seeds := []string{
		"string",
		"integer",
		"number",
		"boolean",
		"list(string)",
		"map(list(optional(integer)))",
		"optional(object({ a: string, b: list(number) }))",
		"union(string, integer, null)",
		"tuple(string, integer, boolean)",
		"enum('a', 'b', 'c')",
		"opaque",
	}
	for _, s := range seeds {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > maxParseFuzzBytes {
			return
		}
		typ, err := ParseType("fuzz.ub", src)
		if err != nil {
			return
		}
		if typ == nil {
			t.Fatalf("ParseType returned nil without error")
		}
	})
}

func FuzzInterpolatedSlotParity(f *testing.F) {
	seeds := []string{
		"x",
		"a.b",
		"1 + 2",
		"f('a')",
		"f('}}')",
		"{ a: 1 }",
		"x:04d",
		"1 # }}",
		`0}}\\{{1`,
	}
	for _, s := range seeds {
		f.Add(s)
	}

	f.Fuzz(func(t *testing.T, slot string) {
		if len(slot) > 512 || strings.ContainsAny(slot, "\n\r") {
			return
		}
		wrapped := "{{ " + slot + " }}"
		// An early }} leaves literal text with different escape rules in each form.
		// Use the slot scanner so quoted and nested braces stay in the expression.
		if strings.Contains(slot, "}}") {
			start := Position{Line: 1, Column: 1}
			source := newInterpolatedTripleSource(start, []byte("$"+wrapped))
			if end, _, err := parseInterpolatedSlot(source, 0); err == nil {
				wrapped = wrapped[:end]
			}
		}
		singleSrc := "a: $'pre " + wrapped + " post'\n"
		tripleInlineSrc := "a: $'''pre " + wrapped + " post'''\n"

		f1, err1 := ParseSource("single.ub", []byte(singleSrc))
		f2, err2 := ParseSource("triple.ub", []byte(tripleInlineSrc))
		if (err1 == nil) != (err2 == nil) {
			if strings.Contains(slot, "'") {
				return
			}
			t.Fatalf(
				"single vs triple slot parity mismatch for %q:\nsingle err=%v\ntriple err=%v",
				slot, err1, err2,
			)
		}
		if err1 != nil {
			return
		}
		i1, ok1 := f1.Body.Fields[0].Value.(*InterpolatedString)
		i2, ok2 := f2.Body.Fields[0].Value.(*InterpolatedString)
		if !ok1 || !ok2 {
			t.Fatalf("expected InterpolatedString in both parses")
		}
		if len(i1.Parts) != len(i2.Parts) {
			t.Fatalf(
				"slot %q part count mismatch: single=%d triple=%d",
				slot, len(i1.Parts), len(i2.Parts),
			)
		}
	})
}
