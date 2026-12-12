package compile

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/internal/ownedoutput"
	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/filechange"
)

func buildInputFixture(t *testing.T) (string, string) {
	t.Helper()
	goBin, err := exec.LookPath("go")
	require.NoError(t, err)
	root := t.TempDir()
	require.NoError(t, os.CopyFS(root, os.DirFS("testdata/go/build-inputs")))
	return goBin, root
}

func TestBuildInputsTrackLocalImplementations(t *testing.T) {
	t.Setenv("CGO_ENABLED", "1")
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")
	before, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{12}$`), before.Revision)
	require.NoError(t, before.verify(goBin, dir))

	for _, path := range []string{
		"factory/main.go", "factory/factory.assets", "library/library.go",
		"helper/helper.go", "core/helper/helper.go", "library/data/message.txt",
		"library/engine/native.c", "library/native/detail.h", "library/go.mod",
	} {
		t.Run(path, func(t *testing.T) {
			path = filepath.Join(root, path)
			original, err := os.ReadFile(path)
			require.NoError(t, err)
			body := append([]byte(nil), original...)
			if strings.HasSuffix(path, ".go") || strings.HasSuffix(path, ".c") ||
				strings.HasSuffix(path, ".h") || strings.HasSuffix(path, "go.mod") {
				body = append(body, []byte("\n// changed input\n")...)
			} else {
				body = append(body, []byte("changed input")...)
			}
			require.NoError(t, os.WriteFile(path, body, 0o644))
			t.Cleanup(func() { require.NoError(t, os.WriteFile(path, original, 0o644)) })
			after, err := readBuildInputs(goBin, dir)
			require.NoError(t, err)
			require.NotEqual(t, before.Revision, after.Revision)
			require.ErrorContains(t, before.verify(goBin, dir), "changed during compilation")
		})
	}
}

func TestBuildInputsIgnoreCheckoutPathsAndUnlinkedFiles(t *testing.T) {
	goBin, first := buildInputFixture(t)
	_, second := buildInputFixture(t)
	var revisions []string
	for _, root := range []string{first, second} {
		dir := filepath.Join(root, "factory")
		path := filepath.Join(dir, "go.mod")
		body, err := os.ReadFile(path)
		require.NoError(t, err)
		for _, name := range []string{"library", "helper", "core"} {
			body = []byte(strings.ReplaceAll(string(body), "../"+name, filepath.Join(root, name)))
		}
		require.NoError(t, os.WriteFile(path, body, 0o644))
		inputs, err := readBuildInputs(goBin, dir)
		require.NoError(t, err)
		revisions = append(revisions, inputs.Revision)
	}
	require.Equal(t, revisions[0], revisions[1])
	for _, path := range []string{
		"library/ignored.go", "library/library_test.go", "helper/notes.txt",
	} {
		path = filepath.Join(first, path)
		body, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, append(body, []byte("\n// ignored edit\n")...), 0o644))
	}
	inputs, err := readBuildInputs(goBin, filepath.Join(first, "factory"))
	require.NoError(t, err)
	require.Equal(t, revisions[0], inputs.Revision)
}

func TestBuildInputsIncludeTargetContext(t *testing.T) {
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")
	t.Setenv("CGO_ENABLED", "0")
	t.Setenv("GOAMD64", "v1")
	before, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	t.Setenv("GOAMD64", "v2")
	after, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	require.NotEqual(t, before.Revision, after.Revision)
	require.ErrorContains(t, before.verify(goBin, dir), "changed during compilation")
	_, err = readBuildInputs("unavailable-go", dir)
	require.ErrorIs(t, err, exec.ErrNotFound)
}

func TestBuildInputsReadGoOverlay(t *testing.T) {
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")
	t.Setenv("CGO_ENABLED", "0")
	plain, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	original := filepath.Join(root, "helper", "helper.go")
	overlaySource := filepath.Join(root, "overlay.go")
	body, err := os.ReadFile(original)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(overlaySource, body, 0o644))
	encoded, err := json.Marshal(map[string]any{"Replace": map[string]string{original: overlaySource}})
	require.NoError(t, err)
	overlay := filepath.Join(root, "overlay.json")
	require.NoError(t, os.WriteFile(overlay, encoded, 0o644))
	t.Setenv("GOFLAGS", "-overlay="+overlay)
	before, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	require.NotEqual(t, plain.Revision, before.Revision)
	require.NoError(t, os.WriteFile(original, []byte("invalid original source"), 0o644))
	require.NoError(t, before.verify(goBin, dir))
	edited := append(body, []byte("\n// overlay edit\n")...)
	require.NoError(t, os.WriteFile(overlaySource, edited, 0o644))
	require.ErrorContains(t, before.verify(goBin, dir), "changed during compilation")
}

func TestPublishCheckedBinaryRejectsChangedSources(t *testing.T) {
	t.Setenv("CGO_ENABLED", "0")
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")
	inputs, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	previous := filepath.Join(dir, "factory")
	require.NoError(t, os.WriteFile(previous, []byte("previous binary"), 0o755))
	changes, err := publishCheckedBinary(dir, "factory", func(staged string) error {
		path := filepath.Join(root, "helper", "helper.go")
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		edited := append(body, []byte("\n// edit while building\n")...)
		if err := os.WriteFile(path, edited, 0o644); err != nil {
			return err
		}
		command := exec.Command(goBin, "build", "-buildvcs=false", "-o", staged, ".")
		command.Dir = dir
		output, err := command.CombinedOutput()
		require.NoError(t, err, string(output))
		return err
	}, func() error { return inputs.verify(goBin, dir) })
	require.ErrorContains(t, err, "changed during compilation: package:example.com/inputs/helper")
	require.Empty(t, changes)
	body, err := os.ReadFile(previous)
	require.NoError(t, err)
	require.Equal(t, "previous binary", string(body))
}

func TestPublishCheckedBinaryPreservesPreviousBinary(t *testing.T) {
	for _, failure := range []string{"", "build", "verification"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "factory")
			_, err := ownedoutput.Apply(dir, ownedoutput.Factory, nil)
			require.NoError(t, err)
			previous := filepath.Join(dir, "staged")
			require.NoError(t, os.WriteFile(previous, []byte("previous binary"), 0o755))
			_, err = ownedoutput.Factory.PublishBinary(dir, "factory", previous)
			require.NoError(t, err)
			cause := errors.New("inputs changed during compilation")
			changes, err := publishCheckedBinary(dir, "factory", func(staged string) error {
				require.NotEqual(t, path, staged)
				require.NoError(t, os.WriteFile(staged, []byte("new binary"), 0o755))
				if failure == "build" {
					return cause
				}
				return nil
			}, func() error {
				if failure == "verification" {
					return cause
				}
				return nil
			})
			body, readErr := os.ReadFile(path)
			require.NoError(t, readErr)
			if failure == "" {
				require.NoError(t, err)
				require.Equal(t, "new binary", string(body))
				require.Equal(t, []filechange.Change{
					{Path: filepath.Join(dir, ownedoutput.ManifestName), Action: filechange.ActionUpdated},
					{Path: path, Action: filechange.ActionUpdated},
				}, changes)
			} else {
				require.ErrorIs(t, err, cause)
				require.Empty(t, changes)
				require.Equal(t, "previous binary", string(body))
			}
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			require.Equal(t, []string{ownedoutput.ManifestName, "factory"}, names)
		})
	}
}

func TestPublishCheckedBinaryRejectsSourceAndExternalTargets(t *testing.T) {
	for _, name := range []string{
		"../outside", "main.go", "library.go", "go.mod", "go.sum", "factory.assets",
		".unobin-generated.json", "nested/factory", `bad\path`, "bad:path", "", ".",
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "output")
			require.NoError(t, os.MkdirAll(dir, 0o755))
			called := false
			changes, err := publishCheckedBinary(dir, name, func(staged string) error {
				called = true
				return os.WriteFile(staged, []byte("binary"), 0o755)
			}, func() error { return nil })
			require.Error(t, err)
			require.Empty(t, changes)
			require.False(t, called)
		})
	}
}

func TestBuildInputsSkipGitAndVendorInNativeScan(t *testing.T) {
	t.Setenv("CGO_ENABLED", "1")
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")
	before, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)

	for _, rel := range []string{
		"library/.git/ignored.h",
		"library/vendor/dep/ignored.h",
	} {
		path := filepath.Join(root, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("// ignored\n"), 0o644))
	}

	after, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	require.Equal(t, before.Revision, after.Revision)
	require.NoError(t, before.verify(goBin, dir))
}

func TestBuildInputInventoryDeduplicatesModuleReads(t *testing.T) {
	dir := t.TempDir()
	goMod := filepath.Join(dir, "go.mod")
	require.NoError(t, os.WriteFile(goMod, []byte("module example.com/mod\n\ngo 1.26\n"), 0o644))

	inventory := buildInputInventory{
		digests:     map[string][32]byte{},
		roots:       map[string]string{dir: "example.com/mod"},
		overlays:    map[string]string{},
		nativeRoots: map[string]bool{},
		seenModules: map[string]bool{},
	}
	pkgOne := buildPackage{
		Dir:        dir,
		ImportPath: "example.com/mod/one",
		Name:       "one",
		Module: &buildModule{
			Path:  "example.com/mod",
			Dir:   dir,
			GoMod: goMod,
			Main:  true,
		},
	}
	require.NoError(t, inventory.readPackage(pkgOne))

	pkgTwo := buildPackage{
		Dir:        dir,
		ImportPath: "example.com/mod/two",
		Name:       "two",
		Module: &buildModule{
			Path:  "example.com/mod",
			Dir:   dir,
			GoMod: filepath.Join(dir, "missing.mod"),
			Main:  true,
		},
	}
	require.NoError(t, inventory.readPackage(pkgTwo))
	require.Contains(t, inventory.digests, "module:example.com/mod/go.mod")
	require.Contains(t, inventory.digests, "package:example.com/mod/one")
	require.Contains(t, inventory.digests, "package:example.com/mod/two")
}

func TestBuildInputInventoryCachesFileDigests(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.go")
	require.NoError(t, os.WriteFile(mainPath, []byte("package main\n"), 0o644))

	inventory := buildInputInventory{
		digests:  map[string][32]byte{},
		overlays: map[string]string{},
	}
	require.NoError(t, inventory.readFile("package:demo/main.go", buildFile{path: mainPath}))
	require.NoError(t, os.Remove(mainPath))
	require.NoError(t, inventory.readFile("factory/main.go", buildFile{path: mainPath}))
	require.Equal(t, inventory.digests["package:demo/main.go"], inventory.digests["factory/main.go"])
}

func TestBuildInputInventoryOverlayMatchesUncleanPath(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "main.go")
	replaced := filepath.Join(dir, "replaced.go")
	require.NoError(t, os.WriteFile(orig, []byte("package main // orig\n"), 0o644))
	require.NoError(t, os.WriteFile(replaced, []byte("package main // replaced\n"), 0o644))

	overlayFile := filepath.Join(dir, "overlay.json")
	overlayJSON := `{"Replace":{"main.go":"replaced.go"}}`
	require.NoError(t, os.WriteFile(overlayFile, []byte(overlayJSON), 0o644))

	inventory := buildInputInventory{
		digests:  map[string][32]byte{},
		overlays: map[string]string{},
	}
	require.NoError(t, inventory.readOverlay(dir, "overlay.json"))

	unclean := dir + string(filepath.Separator) + "." + string(filepath.Separator) + "main.go"
	require.NoError(t, inventory.readFile("main", buildFile{path: unclean}))
	require.NoError(t, inventory.readFile("want", buildFile{path: replaced}))
	require.Equal(t, inventory.digests["want"], inventory.digests["main"])
}

func TestRootFactorySourceSpecUsesProjectRelativeDisplayPath(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "sub", "factory.ub")
	spec := rootFactorySourceSpec(abs, dir, "example.com/app", []byte("\n"))
	require.Equal(t, "sub/factory.ub", spec.ProjectRelPath)
	require.Equal(t, "example.com/app (sub/factory.ub)", spec.DisplayPath)
}

func TestBuildRevisionTracksModuleBytesEmbeddedByGo(t *testing.T) {
	t.Setenv("CGO_ENABLED", "0")
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")
	helper := filepath.Join(root, "helper")
	source := ubtest.ReadFixture(t, "testdata/go/embedded-module/helper.go")
	require.NoError(t, os.WriteFile(filepath.Join(helper, "helper.go"), []byte(source), 0o644))
	path := filepath.Join(helper, "go.mod")
	module, err := os.ReadFile(path)
	require.NoError(t, err)

	var outputs strings.Builder
	var inputs []buildInputs
	for _, target := range []string{"../one", "../two"} {
		mod := string(module) + "\nreplace example.com/unlinked => " + target + "\n"
		require.NoError(t, os.WriteFile(path, []byte(mod), 0o644))
		current, err := readBuildInputs(goBin, dir)
		require.NoError(t, err)
		inputs = append(inputs, current)
		bin := filepath.Join(root, "factory-bin")
		cmd := exec.Command(goBin, "build", "-buildvcs=false", "-o", bin, ".")
		cmd.Dir = dir
		log, err := cmd.CombinedOutput()
		require.NoError(t, err, string(log))
		out, err := exec.Command(bin).Output()
		require.NoError(t, err)
		outputs.Write(out)
	}
	golden := ubtest.ReadFixture(t, "testdata/go/embedded-module/output.txt")
	assert.Equal(t, golden, outputs.String())
	const key = "module:example.com/inputs/helper/go.mod"
	require.Contains(t, inputs[0].digests, key)
	assert.Equal(t, inputs[0].digests[key], inputs[1].digests[key])
	assert.NotEqual(t, inputs[0].Revision, inputs[1].Revision)
	assert.ErrorContains(t, inputs[0].verify(goBin, dir), "package:example.com/inputs/helper/go.mod")
}

func TestBuildRevisionUsesOwnedOutputsAndSelectedSources(t *testing.T) {
	t.Setenv("CGO_ENABLED", "0")
	goBin, root := buildInputFixture(t)
	dir := filepath.Join(root, "factory")
	before, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)

	source := ubtest.ReadFixture(t, filepath.Join(root, "library", "ignored.go"))
	for _, name := range []string{"ignored.go", "nested/library.go", "nested/go.sum"} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(source), 0o644))
	}
	after, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	assert.Equal(t, before.Revision, after.Revision)
	assert.NoError(t, before.verify(goBin, dir))

	selected := strings.Replace(source, "//go:build ignore", "", 1)
	selected = strings.Replace(selected, "func main()", "func extra()", 1)
	path := filepath.Join(dir, "extra.go")
	require.NoError(t, os.WriteFile(path, []byte(selected), 0o644))
	used, err := readBuildInputs(goBin, dir)
	require.NoError(t, err)
	assert.NotEqual(t, before.Revision, used.Revision)
	var keys []string
	for key := range used.digests {
		if strings.HasPrefix(key, "factory/") ||
			strings.HasPrefix(key, "package:example.com/inputs/factory/") {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	want := ubtest.ReadFixture(t, "testdata/build-inventory.txt")
	assert.Equal(t, want, strings.Join(keys, "\n")+"\n")
}

func TestPublishCheckedBinaryPreservesConcurrentEdits(t *testing.T) {
	dir := t.TempDir()
	_, err := ownedoutput.Apply(dir, ownedoutput.Factory, nil)
	require.NoError(t, err)
	path := filepath.Join(dir, "factory")
	manifest := filepath.Join(dir, ownedoutput.ManifestName)
	before := ubtest.ReadFixture(t, manifest)
	script := ubtest.ReadFixture(t, "testdata/deploy.sh")
	_, err = publishCheckedBinary(dir, "factory", func(staged string) error {
		return os.WriteFile(staged, []byte("built"), 0o755)
	}, func() error {
		return os.WriteFile(path, []byte(script), 0o755)
	})
	require.ErrorContains(t, err, "refuse to replace")
	require.Equal(t, script, ubtest.ReadFixture(t, path))
	require.Equal(t, before, ubtest.ReadFixture(t, manifest))
}
