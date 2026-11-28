package goschema

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/goschema/testdata/nonpersistentconfig"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
)

func TestSourceConfigurationNonpersistentPathsMatchReflection(t *testing.T) {
	schema, warnings, err := Read("testdata/nonpersistentconfig")
	require.NoError(t, err)
	require.Empty(t, warnings)
	view, err := cfg.View(nonpersistentconfig.Library().Configuration)
	require.NoError(t, err)
	require.Equal(t, view.NonpersistentPaths, schema.ConfigurationNonpersistentPaths)
	require.Equal(t, view.Fields, schema.ConfigurationFields)
	require.Equal(t, view.SchemaDigest, schema.ConfigurationDigest)
}

func TestSourceNonpersistentFieldsRequireTheirLibraryAPI(t *testing.T) {
	source, err := os.ReadFile("testdata/nonpersistentconfig/library.go")
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "library.go"),
		[]byte(strings.ReplaceAll(string(source), `RequiredAPI: "1.2"`, `RequiredAPI: "1.1"`)), 0o644))
	_, _, err = Read(dir)
	require.ErrorContains(t, err, "1.2")
}

func TestSourceRejectsNonpersistentTagsOnConstructInputsAndOutputs(t *testing.T) {
	original, err := os.ReadFile("testdata/nonpersistentconfig/library.go")
	require.NoError(t, err)
	for _, category := range []struct{ field, registration, constructor string }{
		{"Resources", "Resource", "MakeResource"},
		{"DataSources", "DataSource", "MakeDataSource"},
		{"Actions", "Action", "MakeAction"},
	} {
		t.Run(category.field, func(t *testing.T) {
			dir := t.TempDir()
			arguments := ""
			if category.field == "Resources" {
				arguments = "runtime.ResourceDefinition[Session, *Session, *Configuration]{SchemaVersion: 1}"
			}
			registration := fmt.Sprintf("%s: map[string]runtime.%sRegistration{\n"+
				"\"bad\": runtime.%s[Session, *Session, *Configuration](%s),\n},\n",
				category.field, category.registration, category.constructor, arguments)
			source := strings.Replace(string(original), "Compatibility:", registration+"Compatibility:", 1)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "library.go"), []byte(source), 0o644))
			_, _, err := Read(dir)
			require.ErrorContains(t, err, "allow-nonpersistent option is only valid on configuration")
		})
	}
}

func TestSourceSkipsIgnoredFieldAndChecksReturnedAPI(t *testing.T) {
	original, err := os.ReadFile("testdata/nonpersistentconfig/library.go")
	require.NoError(t, err)
	t.Run("skipped nested field", func(t *testing.T) {
		dir := t.TempDir()
		extra := "type OkInput struct { Ignored Session `ub:\"-\"` }\n" +
			"func (*OkInput) Read(context.Context, *Configuration) (*OkInput, error) {\n" +
			"\treturn &OkInput{}, nil\n}\n"
		source := strings.Replace(string(original), "import (", "import (\n\t\"context\"", 1)
		source = strings.Replace(source, "type Session struct", extra+"\ntype Session struct", 1)
		reg := "DataSources: map[string]runtime.DataSourceRegistration{\n" +
			"\"ok\": runtime.MakeDataSource[OkInput, *OkInput, *Configuration](),\n},\n"
		source = strings.Replace(source, "Compatibility:", reg+"Compatibility:", 1)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "library.go"), []byte(source), 0o644))
		_, _, err := Read(dir)
		require.NoError(t, err)
	})
	t.Run("decoy compatibility literal", func(t *testing.T) {
		dir := t.TempDir()
		decoy := "_ = runtime.Library{Compatibility: " +
			"runtime.LibraryCompatibility{RequiredAPI: \"1.2\"}}\n\treturn"
		source := strings.ReplaceAll(string(original),
			`Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.2"},`, "")
		source = strings.Replace(source, "return", decoy, 1)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "library.go"), []byte(source), 0o644))
		_, _, err := Read(dir)
		require.ErrorContains(t, err, "1.2")
	})
}
