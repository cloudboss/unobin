package project

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"

	"github.com/cloudboss/unobin/pkg/goschema"
	"github.com/cloudboss/unobin/pkg/toolchain"
)

// UnobinSchemaRoots returns the module roots schema extraction should
// read beyond a library's own: the unobin module when its source is
// reachable, otherwise nothing. replaceUnobin may be a relative path.
// stderr receives toolchain progress when a cache miss downloads the
// module.
func UnobinSchemaRoots(stderr io.Writer, replaceUnobin, version string) []goschema.ModuleRoot {
	replaceAbs := replaceUnobin
	if replaceAbs != "" {
		if abs, err := filepath.Abs(replaceAbs); err == nil {
			replaceAbs = abs
		}
	}
	root, ok := unobinModuleRoot(replaceAbs, version, currentUnobinSourceRoot, func(v string) error {
		return downloadUnobinModule(stderr, v)
	})
	if !ok {
		return nil
	}
	return []goschema.ModuleRoot{root}
}

func unobinModuleRoot(
	replaceAbs, version string,
	sourceRoot func() (string, bool),
	download func(version string) error,
) (goschema.ModuleRoot, bool) {
	if replaceAbs != "" {
		return goschema.ModuleRoot{Path: toolchain.UnobinModulePath, Dir: replaceAbs}, true
	}
	localVersion := version == "dev" || strings.HasSuffix(version, "+dirty")
	if localVersion {
		if root, ok := sourceModuleRoot(sourceRoot); ok {
			return root, true
		}
	}
	version = downloadableUnobinVersion(version)
	if version == "" || version == "dev" {
		return goschema.ModuleRoot{}, false
	}
	escapedPath, err := module.EscapePath(toolchain.UnobinModulePath)
	if err != nil {
		return goschema.ModuleRoot{}, false
	}
	escapedVersion, err := module.EscapeVersion(version)
	if err != nil {
		return goschema.ModuleRoot{}, false
	}
	cache := goModCacheDir()
	if cache == "" {
		return goschema.ModuleRoot{}, false
	}
	dir := filepath.Join(cache, filepath.FromSlash(escapedPath)+"@"+escapedVersion)
	if !dirExists(dir) {
		if download == nil || download(version) != nil || !dirExists(dir) {
			if !localVersion {
				return sourceModuleRoot(sourceRoot)
			}
			return goschema.ModuleRoot{}, false
		}
	}
	return goschema.ModuleRoot{Path: toolchain.UnobinModulePath, Dir: dir}, true
}

func sourceModuleRoot(sourceRoot func() (string, bool)) (goschema.ModuleRoot, bool) {
	if sourceRoot == nil {
		return goschema.ModuleRoot{}, false
	}
	dir, ok := sourceRoot()
	if !ok {
		return goschema.ModuleRoot{}, false
	}
	return goschema.ModuleRoot{Path: toolchain.UnobinModulePath, Dir: dir}, true
}

func downloadableUnobinVersion(version string) string {
	return strings.TrimSuffix(version, "+dirty")
}

func currentUnobinSourceRoot() (string, bool) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", false
	}
	return unobinSourceRootFromFile(file)
}

func unobinSourceRootFromFile(file string) (string, bool) {
	if !filepath.IsAbs(file) {
		return "", false
	}
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		body, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && modfile.ModulePath(body) == toolchain.UnobinModulePath {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
	}
}

func goModCacheDir() string {
	if v := os.Getenv("GOMODCACHE"); v != "" {
		return v
	}
	if v := os.Getenv("GOPATH"); v != "" {
		first := strings.Split(v, string(os.PathListSeparator))[0]
		return filepath.Join(first, "pkg", "mod")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "go", "pkg", "mod")
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

const failedDownloadCooldown = time.Minute

var failedDownloads = struct {
	mu    sync.Mutex
	until map[string]time.Time
}{until: map[string]time.Time{}}

func downloadUnobinModule(stderr io.Writer, version string) error {
	return downloadUnobinModuleWith(stderr, version, time.Now, runUnobinDownload)
}

func downloadUnobinModuleWith(
	stderr io.Writer,
	version string,
	now func() time.Time,
	run func(io.Writer, string) error,
) error {
	t := now()
	failedDownloads.mu.Lock()
	retryAfter, failed := failedDownloads.until[version]
	failedDownloads.mu.Unlock()
	if failed && t.Before(retryAfter) {
		return fmt.Errorf("download of %s@%s failed recently; retry later",
			toolchain.UnobinModulePath, version)
	}
	err := run(stderr, version)
	failedDownloads.mu.Lock()
	if err != nil {
		failedDownloads.until[version] = t.Add(failedDownloadCooldown)
	} else {
		delete(failedDownloads.until, version)
	}
	failedDownloads.mu.Unlock()
	return err
}

func runUnobinDownload(stderr io.Writer, version string) error {
	goBin, err := toolchain.Ensure(stderr)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "unobin-modroot-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	gomod := "module m\n\ngo " + GoMajorMinor() + "\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644); err != nil {
		return err
	}
	cmd := exec.Command(goBin, "mod", "download", toolchain.UnobinModulePath+"@"+version)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go mod download %s@%s: %w: %s",
			toolchain.UnobinModulePath, version, err, strings.TrimSpace(out.String()))
	}
	return nil
}
