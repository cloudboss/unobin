package goschema

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/typecheck"
)

func TestReadHandlesDoubleQuotedTagsRawStringsAndQuotedGoMod(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "go.mod"),
		[]byte("module \"example.com/lib\" // comment\n\ngo 1.26\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "library.go"),
		[]byte(`package lib

import "github.com/cloudboss/unobin/pkg/runtime"

type Input struct {
	Token string "ub:\"api-token,sensitive\""
}

type Output struct {
	Value string
}

func Library() *runtime.Library {
	return &runtime.Library{
		Resources: map[string]runtime.ResourceType{
			`+"`raw-name`"+`: runtime.MakeResource[Input, Output, any](runtime.ResourceDefinition[Input, Output, any]{}),
		},
	}
}
`),
		0o644,
	))

	require.Equal(t, "example.com/lib", readGoModPath(dir))

	schema, warnings, err := Read(dir)
	require.NoError(t, err)
	require.Empty(t, warnings)
	res, ok := schema.Resources["raw-name"]
	require.True(t, ok, "expected raw backtick key in Resources")
	require.Contains(t, res.Inputs, "api-token")
	require.Equal(t, typecheck.TString(), res.Inputs["api-token"])
	require.Contains(t, res.SensitiveInputs, "api-token")
}

func TestReadIncludesExportedEmbeddedStructFields(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "go.mod"),
		[]byte("module example.com/embed\n\ngo 1.26\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "library.go"),
		[]byte(`package embed

import "github.com/cloudboss/unobin/pkg/runtime"

type CommonMeta struct {
	Name string
}

type hiddenMeta struct {
	Secret string
}

type Input struct {
	CommonMeta
	*hiddenMeta
}

type Output struct {
	ID string
}

func Library() *runtime.Library {
	return &runtime.Library{
		Resources: map[string]runtime.ResourceType{
			"item": runtime.MakeResource[Input, Output, any](runtime.ResourceDefinition[Input, Output, any]{}),
		},
	}
}
`),
		0o644,
	))

	schema, warnings, err := Read(dir)
	require.NoError(t, err)
	require.Empty(t, warnings)
	res := schema.Resources["item"]
	require.Contains(t, res.Inputs, "common-meta")
	require.Equal(t, typecheck.Object, res.Inputs["common-meta"].Kind)
	require.NotContains(t, res.Inputs, "hidden-meta")
}
