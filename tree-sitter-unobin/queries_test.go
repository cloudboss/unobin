package tree_sitter_unobin_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/toolchain"
)

func TestQueryFilesExist(t *testing.T) {
	for _, path := range []string{
		"queries/highlights.scm",
		"queries/locals.scm",
		"queries/tags.scm",
		"queries/folds.scm",
	} {
		body := readQueryFile(t, path)
		require.NotEmpty(t, body)
	}
}

func TestPackageScriptsPinTreeSitterCLI(t *testing.T) {
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	body, err := os.ReadFile("package.json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(body, &pkg))

	for _, name := range []string{"generate", "compile", "test"} {
		script := pkg.Scripts[name]
		require.Contains(t, script, "tree-sitter-cli@"+toolchain.TreeSitter.Version)
		require.Contains(t, script, "tree-sitter")
	}
	require.Contains(t, pkg.Scripts["compile"], "src/libtree-sitter-unobin.so")
}

func TestQueriesValidateWithTreeSitter(t *testing.T) {
	sample := "../pkg/lsp/testdata/ub/completion/valid/factory.ub"
	require.FileExists(t, sample)

	for _, path := range []string{
		"queries/highlights.scm",
		"queries/locals.scm",
		"queries/tags.scm",
		"queries/folds.scm",
	} {
		cmd := treeSitterCommand(t,
			"query", "--grammar-path", ".", "--quiet", path, sample)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
	}
}

func TestHighlightsIncludeAssetSyntax(t *testing.T) {
	body := readQueryFile(t, "queries/highlights.scm")

	require.Contains(t, body, "actions|assets|constraints")
	require.Contains(t, body, "@each|action|asset|data-source")
	require.Contains(t, body, "|description|")
	require.NotContains(t, body, "|configurations|")
	require.NotContains(t, body, "|library|")
	require.NotContains(t, body, "@self")
}

func TestHighlightsCaptureAssetSyntax(t *testing.T) {
	sample := "../pkg/lsp/testdata/ub/assets/valid/factory.ub"
	require.FileExists(t, sample)

	cmd := treeSitterCommand(t,
		"query", "--grammar-path", ".", "queries/highlights.scm", sample)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	captures := queryCaptures(string(out))

	require.Contains(t, captures["font-lock-keyword-face"], "assets")
	require.Contains(t, captures["font-lock-builtin-face"], "asset")
}

func TestTagsQueryCapturesDeclarationNames(t *testing.T) {
	sample := "../pkg/lsp/testdata/ub/symbols/valid/factory.ub"
	require.FileExists(t, sample)

	cmd := treeSitterCommand(t,
		"query", "--grammar-path", ".", "queries/tags.scm", sample)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	names := tagCaptureNames(string(out))

	for _, name := range []string{"region", "full-name", "server", "lookup", "deploy", "endpoint"} {
		require.Contains(t, names, name)
	}
	for _, name := range []string{"ami-id", "name", "value", "resources", "outputs"} {
		require.NotContains(t, names, name)
	}
}

func treeSitterCommand(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	path, err := toolchain.EnsureTreeSitter(nil)
	require.NoError(t, err)
	return exec.Command(path, args...)
}

func tagCaptureNames(output string) map[string]struct{} {
	re := regexp.MustCompile("capture: \\d+ - name, .* text: `([^`]*)`")
	names := map[string]struct{}{}
	for _, match := range re.FindAllStringSubmatch(output, -1) {
		names[match[1]] = struct{}{}
	}
	return names
}

func queryCaptures(output string) map[string]map[string]struct{} {
	re := regexp.MustCompile("capture: \\d+ - ([^,]+), .* text: `([^`]*)`")
	captures := map[string]map[string]struct{}{}
	for _, match := range re.FindAllStringSubmatch(output, -1) {
		if captures[match[1]] == nil {
			captures[match[1]] = map[string]struct{}{}
		}
		captures[match[1]][match[2]] = struct{}{}
	}
	return captures
}

func readQueryFile(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(body)
}
