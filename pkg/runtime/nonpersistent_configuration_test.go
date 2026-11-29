package runtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

type nonpersistentAccess struct {
	Token    string `ub:"token,allow-nonpersistent"`
	Endpoint string
}

type nonpersistentLibraryConfiguration struct {
	Region  string
	Access  nonpersistentAccess
	Session nonpersistentAccess `ub:"session,allow-nonpersistent"`
}

func TestNonpersistentConfigurationRequiresItsDeclaredAPI(t *testing.T) {
	for _, version := range []string{"", "1.0", "1.1", "1.2"} {
		library := &Library{
			Compatibility: LibraryCompatibility{RequiredAPI: version},
			Configuration: &cfg.ConfigurationType[*nonpersistentLibraryConfiguration]{
				New: func() *nonpersistentLibraryConfiguration { return &nonpersistentLibraryConfiguration{} },
			},
		}
		_, _, err := LibraryConfigSchemaFromLibrary("example.com/library", library)
		if version == "1.2" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, "1.2")
		}
	}
	schemaOnly := &Library{
		Schema: &LibrarySchema{
			HasConfiguration:                true,
			ConfigurationNonpersistentPaths: []string{"token"},
			ConfigurationFields: []typecheck.ObjectField{
				{Name: "token", Type: typecheck.TString()},
			},
		},
	}
	got, ok, err := LibraryConfigSchemaFromLibrary("example.com/library", schemaOnly)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []string{"token"}, got.NonpersistentPaths)
}

func TestReplacementConfigurationCannotOverlapNonpersistentFields(t *testing.T) {
	for _, field := range []AnyConfigurationField[*nonpersistentLibraryConfiguration]{
		ConfigurationField(func(c *nonpersistentLibraryConfiguration) *string { return &c.Access.Token }),
		ConfigurationField(func(c *nonpersistentLibraryConfiguration) *nonpersistentAccess { return &c.Access }),
		ConfigurationField(func(c *nonpersistentLibraryConfiguration) *string { return &c.Session.Endpoint }),
	} {
		_, err := resolveConfigurationFields(
			[]AnyConfigurationField[*nonpersistentLibraryConfiguration]{field},
		)
		require.ErrorContains(t, err, "overlaps allow-nonpersistent")
	}
	_, err := resolveConfigurationFields([]AnyConfigurationField[*nonpersistentLibraryConfiguration]{
		ConfigurationField(func(c *nonpersistentLibraryConfiguration) *string { return &c.Region }),
	})
	require.NoError(t, err)
}

type nonpersistentLookup struct {
	Token string `ub:"token,allow-nonpersistent"`
}

type nonpersistentLookupOutput struct{ Value string }

func (*nonpersistentLookup) Read(context.Context, NoConfig) (*nonpersistentLookupOutput, error) {
	return &nonpersistentLookupOutput{}, nil
}

func (*nonpersistentLookup) Run(context.Context, NoConfig) (*nonpersistentLookupOutput, error) {
	return &nonpersistentLookupOutput{}, nil
}

func TestDataSourceRegistrationRejectsNonpersistentInputTags(t *testing.T) {
	require.Panics(t, func() { MakeDataSource[nonpersistentLookup, *nonpersistentLookupOutput, NoConfig]() })
}

func TestActionRegistrationRejectsNonpersistentInputTags(t *testing.T) {
	require.Panics(t, func() { MakeAction[nonpersistentLookup, *nonpersistentLookupOutput, NoConfig]() })
}

func TestResourceRegistrationRejectsNonpersistentInputAndOutputTags(t *testing.T) {
	require.ErrorContains(t,
		validateReplacementRoots[nonpersistentLookup, *nonpersistentLookupOutput](), "configuration")
	require.ErrorContains(t,
		validateReplacementRoots[nonpersistentLookupOutput, *nonpersistentLookup](), "configuration")
}

func TestTypedPriorDoesNotUseCurrentConfigurationDefaults(t *testing.T) {
	prior, err := makeTypedPrior[nonpersistentLookupOutput, *nonpersistentLookupOutput,
		*nonpersistentLibraryConfiguration](resourcePrior{
		Inputs: map[string]any{"value": "input"}, Outputs: map[string]any{"value": "output"},
		Configuration: map[string]any{"region": "historical"},
	})
	require.NoError(t, err)
	require.Equal(t, "historical", prior.Configuration.Region)
	require.Empty(t, prior.Configuration.Access.Token)
	require.Empty(t, prior.Configuration.Session.Token)
}
