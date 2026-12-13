package resolve

import (
	"strings"
	"testing"
)

func FuzzParseImportRef(f *testing.F) {
	f.Add("example.com/repo")
	f.Add("example.com/repo//sub/pkg")
	f.Add("./local/pkg")
	f.Add("../sibling")
	f.Add("./.hidden/pkg")
	f.Add("example.com/repo//.hidden")
	f.Add("example.com/repo//a//b")
	f.Add("")

	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 512 {
			return
		}
		ref, err := ParseImportRef(raw)
		if err != nil {
			return
		}
		switch r := ref.(type) {
		case *LocalImport:
			if HasHiddenPathSegment(r.Path) {
				t.Fatalf("ParseImportRef accepted hidden local path %q", r.Path)
			}
		case *RemoteImport:
			if !strings.ContainsRune(r.URL, '/') {
				t.Fatalf("ParseImportRef accepted hostless URL %q", r.URL)
			}
			for _, part := range []string{r.URL, r.Subdir} {
				if part == "" {
					continue
				}
				for seg := range strings.SplitSeq(part, "/") {
					if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
						t.Fatalf("ParseImportRef accepted unsafe remote segment %q in %q", seg, raw)
					}
				}
			}
		}
	})
}
