package toolchain

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/cloudboss/cachedeps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureGzipDependency(t *testing.T) {
	setTestCacheRoot(t)
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write([]byte("standalone executable"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := w.Write(compressed.Bytes())
		assert.NoError(t, err)
	}))
	defer server.Close()
	dep := cachedeps.Dependency{
		Name: "cli.gz", Version: "test", Format: cachedeps.Binary,
		URLs: map[cachedeps.Platform]string{
			{OS: runtime.GOOS, Arch: runtime.GOARCH}: server.URL,
		},
	}
	cache := cachedeps.New("tools")
	path, err := ensureGzipDependency(cache, dep)
	require.NoError(t, err)
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "standalone executable", string(body))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
	server.Close()
	cached, err := ensureGzipDependency(cache, dep)
	require.NoError(t, err)
	assert.Equal(t, path, cached)
}

func TestEnsureGzipDependencyRejectsInvalidArchive(t *testing.T) {
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write([]byte("standalone executable"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	tests := []struct {
		name string
		data []byte
	}{
		{"invalid header", []byte("invalid archive")},
		{"truncated payload", compressed.Bytes()[:compressed.Len()-8]},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setTestCacheRoot(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, err := w.Write(tt.data)
				assert.NoError(t, err)
			}))
			defer server.Close()
			dep := cachedeps.Dependency{
				Name: "cli.gz", Version: "invalid", Format: cachedeps.Binary,
				URLs: map[cachedeps.Platform]string{
					{OS: runtime.GOOS, Arch: runtime.GOARCH}: server.URL,
				},
			}
			cache := cachedeps.New("tools")
			_, err := ensureGzipDependency(cache, dep)
			require.Error(t, err)
			root, err := cache.Root()
			require.NoError(t, err)
			_, err = os.Stat(filepath.Join(root, dep.CacheKey()) + ".bin")
			require.ErrorIs(t, err, os.ErrNotExist)
			partial, err := filepath.Glob(filepath.Join(root, ".tree-sitter-*"))
			require.NoError(t, err)
			assert.Empty(t, partial)
		})
	}
}

func TestRegistryHasCurrentPlatform(t *testing.T) {
	platform := cachedeps.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}
	for _, dep := range All {
		_, ok := dep.URLs[platform]
		assert.True(t, ok, "%s missing URL for %s/%s",
			dep.Name, runtime.GOOS, runtime.GOARCH)
		_, ok = dep.SHA256[platform]
		assert.True(t, ok, "%s missing SHA256 for %s/%s",
			dep.Name, runtime.GOOS, runtime.GOARCH)
	}
}

func TestEnsureDependencyLocksConcurrentCalls(t *testing.T) {
	setTestCacheRoot(t)
	cache := cachedeps.New("unobin-test")
	dep := cachedeps.Dependency{Name: "go", Version: "concurrent"}
	const workers = 8
	var mu sync.Mutex
	active := 0
	maxActive := 0
	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			<-start
			_, err := ensureDependency(cache, dep, func() (string, error) {
				mu.Lock()
				active++
				if active > maxActive {
					maxActive = active
				}
				current := active
				mu.Unlock()
				defer func() {
					mu.Lock()
					active--
					mu.Unlock()
				}()
				if current > 1 {
					return "", fmt.Errorf("%d concurrent cache fills", current)
				}
				time.Sleep(10 * time.Millisecond)
				return "cached", nil
			})
			errs <- err
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 1, maxActive)
}

func TestEnsureDependencyReleasesLockAfterError(t *testing.T) {
	setTestCacheRoot(t)
	cache := cachedeps.New("unobin-test")
	dep := cachedeps.Dependency{Name: "go", Version: "error"}
	boom := errors.New("boom")

	_, err := ensureDependency(cache, dep, func() (string, error) {
		return "", boom
	})
	require.ErrorIs(t, err, boom)

	got, err := ensureDependency(cache, dep, func() (string, error) {
		return "cached", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "cached", got)
}

func setTestCacheRoot(t *testing.T) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CACHE_HOME", root)
	t.Setenv("LOCALAPPDATA", root)
}
