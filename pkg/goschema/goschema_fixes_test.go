package goschema

import (
	"go/parser"
	"math"
	"os"
	"path/filepath"
	"strings"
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

func TestReadTreatsNonEmptyInterfaceAsUnknown(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "go.mod"),
		[]byte("module example.com/iface\n\ngo 1.26\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "library.go"),
		[]byte(`package iface

import "github.com/cloudboss/unobin/pkg/runtime"

type Input struct {
	Reader interface{ Read([]byte) (int, error) }
	AnyVal interface{}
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
	res := schema.Resources["item"]
	require.Equal(t, typecheck.Unknown, res.Inputs["reader"].Kind)
	require.Equal(t, typecheck.Opaque, res.Inputs["any-val"].Kind)
	require.NotEmpty(t, warnings)
}

func TestReadDoesNotDuplicateNestedOpenStructErrors(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "go.mod"),
		[]byte("module example.com/dup\n\ngo 1.26\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "library.go"),
		[]byte(`package dup

import "github.com/cloudboss/unobin/pkg/runtime"

type Nested struct {
	Extra map[string]int `+"`ub:\",remain\"`"+`
}

type Input struct {
	Nested Nested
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

	_, _, err := Read(dir)
	require.Error(t, err)
	require.Equal(t, 1,
		strings.Count(err.Error(), "remainder field must be a string-keyed map of opaque values"),
		"remainder error must be emitted once, got: %v", err)
}

func TestSourceIntAndNumberHandleMinInt64AndUnaryPlus(t *testing.T) {
	expr, err := parser.ParseExpr("-9223372036854775808")
	require.NoError(t, err)
	got, ok := sourceInt(expr)
	require.True(t, ok)
	require.Equal(t, int64(math.MinInt64), got)

	plusInt, err := parser.ParseExpr("+42")
	require.NoError(t, err)
	got, ok = sourceInt(plusInt)
	require.True(t, ok)
	require.Equal(t, int64(42), got)

	plusNum, err := parser.ParseExpr("+1.5")
	require.NoError(t, err)
	gotNum, ok := sourceNumber(plusNum)
	require.True(t, ok)
	require.Equal(t, 1.5, gotNum)
}

func TestReadRecognizesSharedTagOptions(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "go.mod"),
		[]byte("module example.com/tags\n\ngo 1.26\n"),
		0o644,
	))
	require.NoError(t, os.WriteFile(
		filepath.Join(dir, "library.go"),
		[]byte(`package tags

import "github.com/cloudboss/unobin/pkg/runtime"

type Common struct {
	Region string `+"`ub:\"region,omitempty\"`"+`
}

type Input struct {
	Common `+"`ub:\",squash\"`"+`
	Token  string `+"`ub:\"api-token,omitempty,sensitive\"`"+`
}

type Output struct {
	ID string
}

func Library() *runtime.Library {
	return &runtime.Library{
		Resources: map[string]runtime.ResourceType{
			"item": runtime.MakeResource[Input, Output, any](
				runtime.ResourceDefinition[Input, Output, any]{},
			),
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
	require.Contains(t, res.Inputs, "api-token")
	require.Contains(t, res.SensitiveInputs, "api-token")
	require.Contains(t, res.Inputs, "common")
}
