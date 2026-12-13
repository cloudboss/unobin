package syntax

import (
	"testing"

	"github.com/cloudboss/unobin/internal/ubtest"
)

const maxSyntaxFuzzBytes = 8 << 10

var syntaxRolePaths = []string{
	"factory.ub",
	"stack.ub",
	"project.ub",
	"project-lock.ub",
	"library.ub",
	"",
}

func FuzzSyntaxParseAndValidate(f *testing.F) {
	seeds, err := ubtest.CollectFuzzSeeds(
		maxSyntaxFuzzBytes,
		"testdata/ub/lower",
		"testdata/ub/validate",
		"testdata/ub/parse-source",
	)
	if err != nil {
		f.Fatalf("collect syntax seeds: %v", err)
	}
	for i, src := range seeds {
		f.Add(uint8(i%len(syntaxRolePaths)), src)
	}
	f.Add(uint8(0), []byte("factory: {}\n"))
	f.Add(uint8(1), []byte("stack: {}\n"))
	f.Add(uint8(2), []byte("project: {}\n"))
	f.Add(uint8(3), []byte("project-lock: { version: 1 }\n"))
	f.Add(uint8(4), []byte("library: {}\n"))

	f.Fuzz(func(t *testing.T, role uint8, src []byte) {
		if len(src) > maxSyntaxFuzzBytes {
			return
		}
		path := syntaxRolePaths[int(role)%len(syntaxRolePaths)]
		file1, err1 := ParseSource(path, src)
		file2, err2 := ParseSource(path, src)
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("ParseSource nondeterministic: err1=%v err2=%v", err1, err2)
		}
		if err1 != nil {
			return
		}
		errs1 := ValidateFile(file1)
		errs2 := ValidateFile(file2)
		if errs1.Len() != errs2.Len() {
			t.Fatalf("ValidateFile nondeterministic: %d vs %d", errs1.Len(), errs2.Len())
		}
	})
}
