package stateref

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzParseStateRefAndInstanceKey(f *testing.F) {
	f.Add("resource.web", "prod")
	f.Add("resource.app/resource.sg", "us-east-1")
	f.Add("resource.app['']", "")
	f.Add("resource.app['a\\'b\\\\c\\nd']", "a'b\\c\nd")
	f.Add("resource.app['a\\\nb']", "x/y")
	f.Add("resource.aws.vpc.main", "k")
	f.Add("resource.app[0]", "0")
	f.Add("resource.app.id", "id")

	f.Fuzz(func(t *testing.T, raw, key string) {
		if len(raw) > 512 || len(key) > 256 {
			return
		}
		if ref, err := ParseStateRef(raw); err == nil {
			rendered := ref.String()
			reparsed, err := ParseStateRef(rendered)
			if err != nil {
				t.Fatalf("ParseStateRef(%q) failed after rendering %q: %v", rendered, raw, err)
			}
			if rendered != reparsed.String() {
				t.Fatalf("ParseStateRef inverse mismatch: %q vs %q", rendered, reparsed.String())
			}
		}
		_, _ = Parse(raw)
		_ = ValidateAddress(raw)
		_, _ = DeclarationAddress(raw)
		_, _ = Parent(raw)
		_, _, _, _ = SplitInstanceKey(raw)

		if utf8.ValidString(key) {
			appended, err := AppendInstanceKey("resource.web", key)
			if err != nil {
				t.Fatalf("AppendInstanceKey failed for valid UTF-8 key %q: %v", key, err)
			}
			tmpl, gotKey, hasKey, err := SplitInstanceKey(appended)
			if err != nil || !hasKey || tmpl != "resource.web" || gotKey != key {
				t.Fatalf(
					"AppendInstanceKey/SplitInstanceKey mismatch for %q: got (%q,%q,%v,%v)",
					key, tmpl, gotKey, hasKey, err,
				)
			}
			if strings.ContainsAny(appended, "\n\r") {
				t.Fatalf("AppendInstanceKey emitted raw newline in %q", appended)
			}
		}
	})
}
