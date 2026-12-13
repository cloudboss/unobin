package asset

import (
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang/syntax"
)

func historicalCacheDir(
	t *testing.T, catalog *Catalog, cache *Cache, token string,
) (string, completion) {
	t.Helper()
	ref, ok := catalog.Reference(token)
	require.True(t, ok)
	dir, err := cache.referenceDirectory(ref)
	require.NoError(t, err)
	completed, err := readCompletion(dir, *ref)
	require.NoError(t, err)
	return dir, completed
}

func TestHistoricalCacheVerifiesPayloadsAgainstEntryIdentity(t *testing.T) {
	cases := []struct {
		name      string
		execFile  bool
		directory bool
		asPath    bool
		corrupt   func(t *testing.T, payloadPath string)
	}{
		{
			name:   "file path truncated",
			asPath: true,
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				mode := mustStat(t, p).Mode().Perm()
				require.NoError(t, os.Chmod(p, 0o600))
				require.NoError(t, os.Truncate(p, 0))
				require.NoError(t, os.Chmod(p, mode))
			},
		},
		{
			name: "file bytes truncated",
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				mode := mustStat(t, p).Mode().Perm()
				require.NoError(t, os.Chmod(p, 0o600))
				require.NoError(t, os.Truncate(p, 0))
				require.NoError(t, os.Chmod(p, mode))
			},
		},
		{
			name:     "executable file bytes truncated",
			execFile: true,
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				mode := mustStat(t, p).Mode().Perm()
				require.NoError(t, os.Chmod(p, 0o600))
				require.NoError(t, os.Truncate(p, 1))
				require.NoError(t, os.Chmod(p, mode))
			},
		},
		{
			name:      "directory zip truncated",
			directory: true,
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				mode := mustStat(t, p).Mode().Perm()
				require.NoError(t, os.Chmod(p, 0o600))
				require.NoError(t, os.Truncate(p, 0))
				require.NoError(t, os.Chmod(p, mode))
			},
		},
		{
			name:      "directory tree short read",
			directory: true,
			asPath:    true,
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				member := filepath.Join(p, "nested", "file")
				mode := mustStat(t, member).Mode().Perm()
				require.NoError(t, os.Chmod(member, 0o600))
				require.NoError(t, os.Truncate(member, 0))
				require.NoError(t, os.Chmod(member, mode))
			},
		},
		{
			name:      "directory tree missing member",
			directory: true,
			asPath:    true,
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				require.NoError(t, os.Remove(filepath.Join(p, "nested", "file")))
			},
		},
		{
			name:      "directory tree extra member",
			directory: true,
			asPath:    true,
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(p, "extra"), []byte("x"), 0o644))
			},
		},
		{
			name:      "directory tree non-normalized mode",
			directory: true,
			asPath:    true,
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				require.NoError(t, os.Chmod(filepath.Join(p, "nested", "file"), 0o600))
			},
		},
		{
			name:      "directory tree non-normalized dir mode",
			directory: true,
			asPath:    true,
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				require.NoError(t, os.Chmod(filepath.Join(p, "nested"), 0o700))
			},
		},
		{
			name:      "directory tree symlink",
			directory: true,
			asPath:    true,
			corrupt: func(t *testing.T, p string) {
				t.Helper()
				require.NoError(t, os.Symlink("nested", filepath.Join(p, "link")))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				catalog *Catalog
				set     *Set
				name    string
			)
			switch {
			case tc.directory:
				catalog, set = cacheCatalog(t, bundleDirectorySet(t))
				name = "tree"
			case tc.execFile:
				captured := bundleCapture(t, fstest.MapFS{
					"factory.ub": &fstest.MapFile{},
					"tool":       &fstest.MapFile{Data: []byte("#!/bin/sh\necho hi\n"), Mode: 0o755},
				}, []syntax.AssetDecl{captureDeclaration("tool", "tool")})
				catalog, set = cacheCatalog(t, captured)
				name = "tool"
			default:
				catalog, set = cacheCatalog(t, bundleFileSet(t, "program", "body\n"))
				name = "program"
			}

			val, err := set.Value(name, "")
			require.NoError(t, err)
			token := string(val.Content)
			if tc.asPath {
				token = string(val.Path)
			}

			root := filepath.Join(t.TempDir(), "cache")
			current, err := NewCache(catalog, root)
			require.NoError(t, err)
			want, err := current.Resolve(token)
			require.NoError(t, err)

			// Intact historical cache control.
			intact, err := NewCache(nil, root)
			require.NoError(t, err)
			got, err := intact.Resolve(token)
			require.NoError(t, err)
			assert.Equal(t, want, got)

			dir, completed := historicalCacheDir(t, catalog, current, token)
			payloadPath := filepath.Join(dir, completed.Payload)
			tc.corrupt(t, payloadPath)

			reopened, err := NewCache(nil, root)
			require.NoError(t, err)
			bad, err := reopened.Resolve(token)
			require.Error(t, err, "damaged historical cache returned %v", bad)
		})
	}
}
