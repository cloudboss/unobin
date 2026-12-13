package gopackage

import (
	"go/build"
	"os"
	"path/filepath"
	"testing"
)

func FuzzGoPackageFlagsAndEnv(f *testing.F) {
	f.Add(`-tags="foo bar" -mod=readonly`, "amd64", "regabi,nocoverageredesign", "CGO_ENABLED=0\nGOFLAGS=-mod=vendor\n")
	f.Add(`'-tags=a b'`, "arm64", "none", "GOOS='linux'\n")
	f.Add(`"unterminated`, "386", "", "# comment\n")

	f.Fuzz(func(t *testing.T, goflags, arch, goexp, goenv string) {
		if len(goflags) > 2048 || len(goexp) > 512 || len(goenv) > 4096 {
			return
		}
		_, _ = splitGoFlags(goflags)
		ctx := Context{
			Build:        build.Context{GOOS: "linux", GOARCH: arch},
			GOEXPERIMENT: goexp,
		}
		_ = experimentTags(ctx)
		envMap := map[string]string{}
		path := filepath.Join(t.TempDir(), "env")
		if err := os.WriteFile(path, []byte(goenv), 0o600); err == nil {
			readGoEnvFile(path, envMap)
		}
		_, _ = architectureTags(arch, goEnv{file: envMap})
	})
}
