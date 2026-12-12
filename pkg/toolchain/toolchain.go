// Package toolchain pins the external tools `unobin compile` shells out
// to and fetches them through a shared cache, so builds use the same
// versions across machines regardless of what is on ${PATH}.
package toolchain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/cloudboss/cachedeps"

	"github.com/cloudboss/unobin/pkg/libraryapi"
)

// UnobinModulePath is the unobin module's path.
const UnobinModulePath = libraryapi.UnobinModulePath

// GoVersion must match both modules and the archive checksums for each platform.
const GoVersion = "1.27.5"

var Go = cachedeps.Dependency{
	Name:    "go",
	Version: GoVersion,
	Format:  cachedeps.TarGz,
	URLs: map[cachedeps.Platform]string{
		{OS: "linux", Arch: "amd64"}:  "https://go.dev/dl/go" + GoVersion + ".linux-amd64.tar.gz",
		{OS: "linux", Arch: "arm64"}:  "https://go.dev/dl/go" + GoVersion + ".linux-arm64.tar.gz",
		{OS: "darwin", Arch: "amd64"}: "https://go.dev/dl/go" + GoVersion + ".darwin-amd64.tar.gz",
		{OS: "darwin", Arch: "arm64"}: "https://go.dev/dl/go" + GoVersion + ".darwin-arm64.tar.gz",
	},
	SHA256: map[cachedeps.Platform]string{
		{OS: "linux", Arch: "amd64"}:  "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91",
		{OS: "linux", Arch: "arm64"}:  "6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb",
		{OS: "darwin", Arch: "amd64"}: "830cfc7aa9cac957f03908131bee2a0e0e5d5b22f1596e2b5dcdd8740e1ee597",
		{OS: "darwin", Arch: "arm64"}: "fc3e42ad253316ca380b8c79650e5949a2070035240bcba14020400eef19d2b0",
	},
}

// All is the set of pinned tools, used by tests to confirm coverage for
// the running platform.
var All = []cachedeps.Dependency{Go, TreeSitter}

const (
	cacheLockPoll       = 50 * time.Millisecond
	cacheLockStaleAfter = 30 * time.Minute
)

// Ensure returns the path to the pinned `go` executable, fetching and
// caching the toolchain under the user cache dir on first use. Progress
// is written to out; pass nil for silent operation. The archive unpacks
// to a top-level `go/` directory, so the executable sits at go/bin/go
// under the returned cache entry.
func Ensure(out io.Writer) (string, error) {
	cache := cachedeps.New("unobin")
	cache.Output = out
	dir, err := ensureDependency(cache, Go, func() (string, error) {
		return cache.Ensure(Go)
	})
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "go", "bin", "go"), nil
}

func ensureDependency(
	cache *cachedeps.Cache,
	dep cachedeps.Dependency,
	ensure func() (string, error),
) (string, error) {
	unlock, err := lockCacheDependency(cache, dep)
	if err != nil {
		return "", err
	}
	defer unlock()
	return ensure()
}

func lockCacheDependency(
	cache *cachedeps.Cache,
	dep cachedeps.Dependency,
) (func(), error) {
	return lockCacheDependencyContext(context.Background(), cache, dep)
}

func lockCacheDependencyContext(
	ctx context.Context,
	cache *cachedeps.Cache,
	dep cachedeps.Dependency,
) (func(), error) {
	root, err := cache.Root()
	if err != nil {
		return nil, err
	}
	lockParent := filepath.Join(root, ".locks")
	if err := os.MkdirAll(lockParent, 0o755); err != nil {
		return nil, err
	}
	lockDir := filepath.Join(lockParent, dep.CacheKey()+".lock")
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := os.Mkdir(lockDir, 0o700); err == nil {
			ownerPath := writeLockOwner(lockDir)
			return func() {
				if ownerPath != "" {
					_ = os.Remove(ownerPath)
				}
				_ = os.Remove(lockDir)
			}, nil
		} else if !os.IsExist(err) {
			return nil, err
		}
		if err := removeStaleCacheLock(lockDir); err != nil {
			return nil, err
		}
		timer := time.NewTimer(cacheLockPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func writeLockOwner(lockDir string) string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	ownerPath := filepath.Join(lockDir, "owner-"+hex.EncodeToString(buf[:]))
	if err := os.WriteFile(ownerPath, nil, 0o600); err != nil {
		return ""
	}
	return ownerPath
}

func removeStaleCacheLock(lockDir string) error {
	info, err := os.Stat(lockDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if time.Since(info.ModTime()) <= cacheLockStaleAfter {
		return nil
	}
	entries, err := os.ReadDir(lockDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		entryPath := filepath.Join(lockDir, entry.Name())
		entryInfo, statErr := entry.Info()
		if os.IsNotExist(statErr) {
			continue
		}
		if statErr != nil {
			return statErr
		}
		if time.Since(entryInfo.ModTime()) <= cacheLockStaleAfter {
			return nil
		}
		if rmErr := os.Remove(entryPath); rmErr != nil && !os.IsNotExist(rmErr) {
			return rmErr
		}
	}
	if err := os.Remove(lockDir); err != nil && !os.IsNotExist(err) {
		// If a fresh holder just created an owner file, leave the active lock intact.
		if curEntries, readErr := os.ReadDir(lockDir); readErr == nil && len(curEntries) > 0 {
			return nil
		}
		return err
	}
	return nil
}
