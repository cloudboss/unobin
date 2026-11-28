package emacs_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnobinTsModeStaticRequirements(t *testing.T) {
	body := readFile(t, "unobin-ts-mode.el")

	require.Contains(t, body, "(provide 'unobin-ts-mode)")
	require.NotContains(t, body, "(define-derived-mode unobin-mode")
	require.Contains(t, body, "(defun unobin-install-treesit-grammar")
	require.Contains(t, body, "(defcustom unobin-treesit-auto-install")
	require.Contains(t, body, "(defcustom unobin-eglot-auto-start")
	require.Contains(t, body, "highlights.scm")
	require.Contains(t, body, "unobin-ts-mode--imenu-create-index")
	require.Contains(t, body, "imenu-create-index-function")
	require.Contains(t, body, "array")
	require.Contains(t, body, "selector_body_value")
	require.Contains(t, body, ";;; unobin-ts-mode.el")
	require.Contains(t, body, "Package-Requires:")
}

func TestUnobinTsModeIncludesAssetHighlights(t *testing.T) {
	body := readFile(t, "unobin-ts-mode.el")

	require.Contains(t, body, `"assets"`)
	require.Contains(t, body, `"asset"`)
}

func TestUnobinTsModeReadme(t *testing.T) {
	body := readFile(t, "README.md")

	require.Contains(t, body, "(use-package unobin-ts-mode")
	require.Contains(t, body, ":ensure t")
	require.NotContains(t, body, "unobin-mode")
	require.NotContains(t, body, "load-path")
	require.NotContains(t, body, "eglot-server-programs")
	require.NotContains(t, body, "treesit-language-source-alist")
	require.Contains(t, body, "Manual highlight check")
	require.Contains(t, body, "M-x completion-at-point")
}

func TestUnobinTsModeByteCompiles(t *testing.T) {
	emacs, err := exec.LookPath("emacs")
	if err != nil {
		t.Skip("emacs not found")
	}
	tmp := t.TempDir()
	source := readFile(t, "unobin-ts-mode.el")
	path := filepath.Join(tmp, "unobin-ts-mode.el")
	require.NoError(t, os.WriteFile(path, []byte(source), 0o644))

	cmd := exec.Command(emacs, "-Q", "--batch", "-f", "batch-byte-compile", path)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func TestUnobinTsModeFontifiesSample(t *testing.T) {
	emacs, err := exec.LookPath("emacs")
	if err != nil {
		t.Skip("emacs not found")
	}
	cwd, err := os.Getwd()
	require.NoError(t, err)
	modePath := filepath.Join(cwd, "unobin-ts-mode.el")
	helperPath := filepath.Join(cwd, "testdata", "fontify.el")
	samplePath := filepath.Join(cwd, "testdata", "highlights.txt")
	grammarDir := filepath.Clean(filepath.Join(
		cwd, "..", "..", "tree-sitter-unobin", "src",
	))
	libraryPath := filepath.Join(grammarDir, "libtree-sitter-unobin.so")
	if _, err := os.Stat(libraryPath); err != nil {
		t.Skip("tree-sitter Unobin shared library not found")
	}
	for name, fallback := range map[string]string{"checkout": "nil", "fallback": "t"} {
		t.Run(name, func(t *testing.T) {
			form := fmt.Sprintf("(unobin-test-fontify %s %s %s %s)",
				strconv.Quote(grammarDir),
				strconv.Quote(modePath),
				strconv.Quote(samplePath),
				fallback,
			)
			cmd := exec.Command(
				emacs, "-Q", "--batch", "--load", helperPath, "--eval", form,
			)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
		})
	}
}

func TestUnobinTsModeFallbackQueriesCompile(t *testing.T) {
	emacs, err := exec.LookPath("emacs")
	if err != nil {
		t.Skip("emacs not found")
	}
	cwd, err := os.Getwd()
	require.NoError(t, err)
	modePath := filepath.Join(cwd, "unobin-ts-mode.el")
	helperPath := filepath.Join(cwd, "testdata", "fontify.el")
	grammarDir := filepath.Clean(filepath.Join(
		cwd, "..", "..", "tree-sitter-unobin", "src",
	))
	libraryPath := filepath.Join(grammarDir, "libtree-sitter-unobin.so")
	if _, err := os.Stat(libraryPath); err != nil {
		t.Skip("tree-sitter Unobin shared library not found")
	}
	form := fmt.Sprintf("(unobin-test-fallback-queries-compile %s %s)",
		strconv.Quote(grammarDir),
		strconv.Quote(modePath),
	)

	cmd := exec.Command(
		emacs, "-Q", "--batch", "--load", helperPath, "--eval", form,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func TestUnobinTsModeCommentsIndentedRegions(t *testing.T) {
	emacs, err := exec.LookPath("emacs")
	if err != nil {
		t.Skip("emacs not found")
	}
	cwd, err := os.Getwd()
	require.NoError(t, err)
	modePath := filepath.Join(cwd, "unobin-ts-mode.el")
	helperPath := filepath.Join(cwd, "testdata", "fontify.el")
	form := fmt.Sprintf("(unobin-test-comment-region %s)", strconv.Quote(modePath))

	cmd := exec.Command(
		emacs, "-Q", "--batch", "--load", helperPath, "--eval", form,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func TestUnobinTsModeUsesReleaseGrammarRecipe(t *testing.T) {
	emacs, err := exec.LookPath("emacs")
	if err != nil {
		t.Skip("emacs not found")
	}
	cwd, err := os.Getwd()
	require.NoError(t, err)
	modePath := filepath.Join(cwd, "unobin-ts-mode.el")
	helperPath := filepath.Join(cwd, "testdata", "fontify.el")

	cmd := exec.Command(
		emacs,
		"-Q",
		"--batch",
		"--load",
		modePath,
		"--load",
		helperPath,
		"--eval",
		"(unobin-test-release-recipe)",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func TestUnobinTsModeUsesCheckoutGrammarRecipe(t *testing.T) {
	emacs, err := exec.LookPath("emacs")
	if err != nil {
		t.Skip("emacs not found")
	}
	cwd, err := os.Getwd()
	require.NoError(t, err)
	modePath := filepath.Join(cwd, "unobin-ts-mode.el")
	helperPath := filepath.Join(cwd, "testdata", "fontify.el")
	grammarDir := filepath.Clean(filepath.Join(cwd, "..", "..", "tree-sitter-unobin"))
	form := fmt.Sprintf(
		"(unobin-test-checkout-recipe %s)", strconv.Quote(grammarDir),
	)

	cmd := exec.Command(
		emacs,
		"-Q",
		"--batch",
		"--load",
		modePath,
		"--load",
		helperPath,
		"--eval",
		form,
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func TestUnobinTsModeKeepsUserEglotServerProgram(t *testing.T) {
	emacs, err := exec.LookPath("emacs")
	if err != nil {
		t.Skip("emacs not found")
	}
	cwd, err := os.Getwd()
	require.NoError(t, err)
	modePath := filepath.Join(cwd, "unobin-ts-mode.el")
	helperPath := filepath.Join(cwd, "testdata", "fontify.el")

	cmd := exec.Command(
		emacs,
		"-Q",
		"--batch",
		"--load",
		modePath,
		"--load",
		helperPath,
		"--eval",
		"(unobin-test-eglot-keeps-user-server-program)",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(body)
}
