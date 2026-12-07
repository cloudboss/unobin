package fs

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWriteFileAtomicConcurrentWriters(t *testing.T) {
	target := filepath.Join(t.TempDir(), "shared.txt")
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 10 {
				body := fmt.Appendf(nil, "writer-%d-iter-%d\n", id, j)
				if err := WriteFileAtomic(target, body, 0o644); err != nil {
					errs <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	_, err := os.ReadFile(target)
	require.NoError(t, err)
}
