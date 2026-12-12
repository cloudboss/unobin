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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudboss/cachedeps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
)

func TestEnsureGzipDependencyRefreshesExpiredRedirect(t *testing.T) {
	setTestCacheRoot(t)
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write([]byte("standalone executable"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.String())
		switch {
		case r.URL.Path == "/expired":
			w.WriteHeader(618)
		case r.URL.Query().Get("unobin-download") == "":
			http.Redirect(w, r, "/expired", http.StatusFound)
		default:
			assert.Equal(t, "1", r.URL.Query().Get("download"))
			_, err := w.Write(compressed.Bytes())
			assert.NoError(t, err)
		}
	}))
	defer server.Close()
	dep := cachedeps.Dependency{
		Name: "cli.gz", Version: "expired", Format: cachedeps.Binary,
		URLs: map[cachedeps.Platform]string{
			{OS: runtime.GOOS, Arch: runtime.GOARCH}: server.URL + "?download=1",
		},
	}
	cache := cachedeps.New("tools")
	path, err := ensureGzipDependency(cache, dep)
	require.NoError(t, err)
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "standalone executable", string(body))
	server.Close()
	require.Len(t, requests, 3)
	assert.Equal(t, []string{"/?download=1", "/expired"}, requests[:2])
	assert.True(t, strings.HasPrefix(requests[2], "/?download=1&unobin-download="))
	assert.Equal(t, server.URL+"?download=1", dep.URLs[cachedeps.Platform{
		OS: runtime.GOOS, Arch: runtime.GOARCH,
	}])
}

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

func TestEnsureDownloadStopsRetrying(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		checksum string
		attempts int
		want     string
	}{
		{name: "missing", status: 404, attempts: 1, want: "HTTP 404"},
		{name: "expired", status: 618, attempts: 3, want: "HTTP 618"},
		{
			name: "checksum after refresh", status: 200, checksum: strings.Repeat("0", 64),
			attempts: 2, want: "checksum mismatch",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setTestCacheRoot(t)
			attempts := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts++
				if tt.checksum != "" && attempts == 1 {
					w.WriteHeader(618)
					return
				}
				w.WriteHeader(tt.status)
				_, err := w.Write([]byte("download"))
				assert.NoError(t, err)
			}))
			defer server.Close()
			platform := cachedeps.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH}
			dep := cachedeps.Dependency{
				Name: "cli", Format: cachedeps.Binary,
				URLs: map[cachedeps.Platform]string{platform: server.URL},
			}
			if tt.checksum != "" {
				dep.SHA256 = map[cachedeps.Platform]string{platform: tt.checksum}
			}
			_, err := ensureDownload(cachedeps.New("tools"), dep)
			require.ErrorContains(t, err, tt.want)
			server.Close()
			assert.Equal(t, tt.attempts, attempts)
		})
	}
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

func TestGoToolchainMatchesProject(t *testing.T) {
	root := filepath.Join("..", "..")
	readVersion := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		mod, err := modfile.ParseLax(path, data, nil)
		require.NoError(t, err)
		require.NotNil(t, mod.Go)
		return mod.Go.Version
	}
	want := readVersion(filepath.Join(root, "go.mod"))
	assert.Equal(t, want, GoVersion)
	assert.Equal(t, GoVersion, Go.Version)
	assert.Equal(t, want, readVersion(filepath.Join(root, "benchmarks", "go.mod")))
	for platform, url := range Go.URLs {
		archive := fmt.Sprintf("go%s.%s-%s.tar.gz", want, platform.OS, platform.Arch)
		assert.Equal(t, "https://go.dev/dl/"+archive, url)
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
