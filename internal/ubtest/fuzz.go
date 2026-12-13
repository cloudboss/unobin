package ubtest

import (
	"crypto/sha256"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SeedFuzz walks dirs for .ub fixtures and adds unique files up to maxBytes
// to f. A maxBytes value of 0 disables the size cap.
func SeedFuzz(f *testing.F, maxBytes int, dirs ...string) {
	f.Helper()
	seeds, err := CollectFuzzSeeds(maxBytes, dirs...)
	if err != nil {
		f.Fatalf("seed fuzz corpus: %v", err)
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
}

func CollectFuzzSeeds(maxBytes int, dirs ...string) ([][]byte, error) {
	seen := make(map[[sha256.Size]byte]bool)
	var seeds [][]byte
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".ub") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if maxBytes > 0 && len(src) > maxBytes {
				return nil
			}
			sum := sha256.Sum256(src)
			if seen[sum] {
				return nil
			}
			seen[sum] = true
			seeds = append(seeds, src)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return seeds, nil
}
