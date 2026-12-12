package runtime

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

func TestRequiredNullConfiguration(t *testing.T) {
	type configuration struct {
		Empty cfg.Null
	}
	ct := &cfg.ConfigurationType[*configuration]{
		New: func() *configuration { return &configuration{} },
	}
	view, err := cfg.View(ct)
	require.NoError(t, err)
	lib := &Library{
		Configuration: ct,
		Schema:        &LibrarySchema{HasConfiguration: true, ConfigurationFields: view.Fields},
	}
	var got strings.Builder
	for _, raw := range []map[string]any{{}, {"empty": "x"}, {"empty": nil}} {
		_, sdkErr := cfg.Decode(ct, raw)
		_, runtimeErr := decodeLibraryConfig(lib, raw)
		fmt.Fprintln(&got, raw, sdkErr == nil, runtimeErr)
	}
	want, err := os.ReadFile("testdata/required-null.txt")
	require.NoError(t, err)
	require.Equal(t, string(want), got.String())
}

func TestLibraryConfigSchemaFromLibrarySchemaUsesSchemaFields(t *testing.T) {
	fields := []typecheck.ObjectField{
		{Name: "region", Type: typecheck.TString(), Defaulted: true},
		{Name: "profile", Type: typecheck.TString(), Optional: true},
	}
	defaults := []lang.DefaultSpec{{Field: "input.region", Value: "'us-west-2'"}}
	constraints := []lang.ConstraintSpec{{
		Kind:    "predicate",
		When:    "true",
		Require: "(@core.length(input.region) >= 1)",
		Message: "region is required",
	}}
	digest := cfg.DigestView(fields, defaults, constraints)

	got, ok := LibraryConfigSchemaFromLibrarySchema("example.com/aws", &LibrarySchema{
		HasConfiguration:         true,
		ConfigurationFields:      fields,
		ConfigurationDefaults:    defaults,
		ConfigurationConstraints: constraints,
		ConfigurationIdentity:    "example.com/config.Configuration",
		ConfigurationDigest:      digest,
	})

	require.True(t, ok)
	require.Equal(t, LibraryConfigSchema{
		Path:        "example.com/aws",
		Identity:    "example.com/config.Configuration",
		Fields:      fields,
		Defaults:    defaults,
		Constraints: constraints,
		Digest:      digest,
	}, got)
	require.Equal(t,
		typecheck.TLibraryConfig(
			"example.com/aws",
			"example.com/config.Configuration",
			digest,
			fields,
		),
		got.TypecheckType())
	require.Equal(t, lang.LibraryConfigSchema{
		Type: &lang.TypeObject{Fields: []*lang.TypeObjectField{
			{Name: "region", Type: &lang.TypeAtomic{Name: "string"}},
			{Name: "profile", Type: &lang.TypeOptional{Elem: &lang.TypeAtomic{Name: "string"}}},
		}},
		Defaults:    defaults,
		Constraints: constraints,
	}, got.LangSchema())
}

func TestLangTypeFromCheckHidesInternalAssetTypes(t *testing.T) {
	require.Equal(
		t,
		&lang.TypeAtomic{Name: "string"},
		langTypeFromCheck(typecheck.TAssetPath()),
	)
	require.Equal(
		t,
		&lang.TypeAtomic{Name: "opaque"},
		langTypeFromCheck(typecheck.TBytes()),
	)
}

func TestLibraryConfigSchemaFromLibrarySchemaConvertsLegacyMap(t *testing.T) {
	got, ok := LibraryConfigSchemaFromLibrarySchema("example.com/aws", &LibrarySchema{
		HasConfiguration: true,
		Configuration: map[string]typecheck.Type{
			"region":  typecheck.TString(),
			"profile": typecheck.TOptional(typecheck.TString()),
		},
	})

	require.True(t, ok)
	require.Equal(t, []typecheck.ObjectField{
		{Name: "profile", Type: typecheck.TString(), Optional: true},
		{Name: "region", Type: typecheck.TString()},
	}, got.Fields)
	require.Equal(t, cfg.DigestView(got.Fields, nil, nil), got.Digest)
}

func TestLibraryConfigSchemaFromLibrarySchemaRejectsUnreadableSchema(t *testing.T) {
	_, ok := LibraryConfigSchemaFromLibrarySchema("example.com/aws", &LibrarySchema{
		HasConfiguration: true,
	})

	require.False(t, ok)
}

func TestLibraryConfigSchemaFromView(t *testing.T) {
	fields := []typecheck.ObjectField{{Name: "region", Type: typecheck.TString()}}
	view := cfg.LibraryConfigView{
		Identity:     "example.com/config.Configuration",
		Fields:       fields,
		Defaults:     []lang.DefaultSpec{{Field: "input.region", Value: "'us-west-2'"}},
		Empty:        false,
		SchemaDigest: cfg.DigestView(fields, nil, nil),
	}

	got := LibraryConfigSchemaFromView("example.com/aws", view)

	require.Equal(t, "example.com/aws", got.Path)
	require.Equal(t, view.Identity, got.Identity)
	require.Equal(t, fields, got.Fields)
	require.Equal(t, view.Defaults, got.Defaults)
	require.Equal(t, view.SchemaDigest, got.Digest)
}

func TestLibraryConfigSchemaFromLibraryUsesRuntimeRegistration(t *testing.T) {
	type configSchema struct {
		Region cfg.String
	}
	lib := &Library{Configuration: &cfg.ConfigurationType[*configSchema]{
		New: func() *configSchema { return &configSchema{} },
	}}

	got, ok, err := LibraryConfigSchemaFromLibrary("example.com/aws", lib)

	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "example.com/aws", got.Path)
	require.Equal(t, []typecheck.ObjectField{{Name: "region", Type: typecheck.TString()}},
		got.Fields)
	require.NotEmpty(t, got.Digest)
}
