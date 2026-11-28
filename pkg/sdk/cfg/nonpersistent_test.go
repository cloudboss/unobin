package cfg

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"
)

type nonpersistentSession struct {
	Name  string
	Token string `ub:"token,sensitive,allow-nonpersistent"`
}

type nonpersistentConfiguration struct {
	Region   string
	Session  nonpersistentSession
	Sessions []nonpersistentSession
	ByName   map[string]nonpersistentSession
	Access   map[string]string `ub:"access,allow-nonpersistent"`
	Wrapped  Object[nonpersistentSession]
	Ignored  string `ub:"-"`
}

func TestConfigurationNonpersistentPathsIncludeNestedContainers(t *testing.T) {
	paths, err := NonpersistentPaths(reflect.TypeFor[*nonpersistentConfiguration]())
	require.NoError(t, err)
	require.Equal(t, []string{"access", "by-name.*.token", "session.token",
		"sessions.*.token", "wrapped.token"}, paths)
	view, err := View(&ConfigurationType[*nonpersistentConfiguration]{
		New: func() *nonpersistentConfiguration { return &nonpersistentConfiguration{} },
	})
	require.NoError(t, err)
	// The digest must distinguish permissions even when field types agree.
	require.NotEqual(t, DigestView(view.Fields, view.Defaults, nil), view.SchemaDigest)
	fields := Describe(&ConfigurationType[*nonpersistentConfiguration]{
		New: func() *nonpersistentConfiguration { return &nonpersistentConfiguration{} },
	})
	require.True(t, fields[4].AllowNonpersistent)
}

type historicalNonpersistentSession struct {
	Name  String
	Token *String `ub:"token,allow-nonpersistent"`
}

type historicalNonpersistentConfiguration struct {
	Region        String
	Token         *String `ub:"access-token,allow-nonpersistent"`
	RequiredToken String  `ub:"required-token,allow-nonpersistent"`
	Session       Object[historicalNonpersistentSession]
	Sessions      List[Object[historicalNonpersistentSession]]
}

func TestHistoricalConfigurationLeavesTemporaryFieldsAtZero(t *testing.T) {
	constructs := 0
	ct := &ConfigurationType[*historicalNonpersistentConfiguration]{
		New: func() *historicalNonpersistentConfiguration {
			constructs++
			return &historicalNonpersistentConfiguration{
				Token: &String{Default: "current-credential-default"},
			}
		},
	}
	live, err := Decode(ct, map[string]any{
		"region": "east", "required-token": "current-credential",
		"session": map[string]any{"name": "public-name"}, "sessions": []any{},
	})
	require.NoError(t, err)
	require.Equal(t, "current-credential-default",
		live.(*historicalNonpersistentConfiguration).Token.Value)
	prior := &historicalNonpersistentConfiguration{Token: &String{Value: "must-be-cleared"}}
	err = DecodeHistorical(prior, map[string]any{
		"region": "east", "session": map[string]any{"name": "public-name"},
		"sessions": []any{map[string]any{"name": "second-name"}},
	})
	require.NoError(t, err)
	require.Equal(t, 1, constructs)
	require.Nil(t, prior.Token)
	require.Empty(t, prior.RequiredToken.Value)
	require.Equal(t, "east", prior.Region.Value)
	require.Equal(t, "public-name", prior.Session.Value.Name.Value)
	require.Nil(t, prior.Session.Value.Token)
	require.Equal(t, "second-name", prior.Sessions.Value[0].Value.Name.Value)
}

func TestNonpersistentPathsMustIdentifyDeclaredFields(t *testing.T) {
	view, err := View(&ConfigurationType[*nonpersistentConfiguration]{
		New: func() *nonpersistentConfiguration { return &nonpersistentConfiguration{} },
	})
	require.NoError(t, err)
	for _, path := range []string{"missing", "session.missing", "session.*.token",
		"sessions.token", "session.token.extra", ".session", "session."} {
		require.Error(t, ValidateNonpersistentPaths(view.Fields, []string{path}))
	}
	require.NoError(t, ValidateNonpersistentPaths(view.Fields,
		[]string{"session", "session.token", "sessions.*.token", "access"}))
}

type historicalSquashedBase struct {
	Region string
}

type historicalSquashedConfig struct {
	historicalSquashedBase `ub:",squash"`
	Token                  string `ub:"token,allow-nonpersistent"`
}

func TestHistoricalConfigurationSupportsSquashedPlainStruct(t *testing.T) {
	prior := &historicalSquashedConfig{Token: "must-be-cleared"}
	err := DecodeHistorical(prior, map[string]any{"region": "east"})
	require.NoError(t, err)
	require.Equal(t, "east", prior.Region)
	require.Empty(t, prior.Token)
}
