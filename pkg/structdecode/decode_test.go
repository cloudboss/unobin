package structdecode

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testConfig struct {
	Region     string
	RoleARN    string `ub:"role-arn"`
	Profile    *string
	Tags       map[string]string
	Subnets    []string
	AssumeRole testAssumeRole `ub:"assume-role"`
	Timeout    time.Duration
}

type testAssumeRole struct {
	ExternalID *string
}

func TestDecodeStructFields(t *testing.T) {
	profile := "dev"
	externalID := "ext"
	var got testConfig
	err := Decode(&got, map[string]any{
		"region":   "us-west-2",
		"role-arn": "arn:aws:iam::1:role/deployer",
		"profile":  profile,
		"tags": map[string]any{
			"env": "test",
		},
		"subnets": []any{"subnet-a", "subnet-b"},
		"assume-role": map[string]any{
			"external-id": externalID,
		},
		"timeout": "250ms",
	})
	require.NoError(t, err)
	require.Equal(t, "us-west-2", got.Region)
	require.Equal(t, "arn:aws:iam::1:role/deployer", got.RoleARN)
	require.Equal(t, "dev", *got.Profile)
	require.Equal(t, map[string]string{"env": "test"}, got.Tags)
	require.Equal(t, []string{"subnet-a", "subnet-b"}, got.Subnets)
	require.Equal(t, "ext", *got.AssumeRole.ExternalID)
	require.Equal(t, 250*time.Millisecond, got.Timeout)
}

func TestDecodeRejectsUnknownKey(t *testing.T) {
	var got testConfig
	err := Decode(&got, map[string]any{"region": "us-west-2", "bogus": true})
	require.Error(t, err)
	require.Contains(t, err.Error(), "bogus")
}

func TestDecodeAcceptsMissingAndNullPointers(t *testing.T) {
	var got testConfig
	err := Decode(&got, map[string]any{"profile": nil})
	require.NoError(t, err)
	require.Nil(t, got.Profile)
	require.Nil(t, got.AssumeRole.ExternalID)
}

func TestDecodeRejectsNonStructDestination(t *testing.T) {
	var got string
	err := Decode(&got, map[string]any{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "pointer to a struct")
}

func TestDecodeRemainderExactNames(t *testing.T) {
	type Manifest struct {
		APIVersion string         `ub:"apiVersion"`
		Kind       string         `ub:"kind"`
		Extra      map[string]any `ub:",remain"`
	}
	value := Manifest{Kind: "default", Extra: map[string]any{"old": true}}
	err := Decode(&value, map[string]any{
		"apiVersion": "v1", "Kind": "extra", "extra": int64(9007199254740993),
	})
	require.NoError(t, err)
	assert.Equal(t, "default", value.Kind)
	assert.Equal(t, "v1", value.APIVersion)
	assert.Equal(t, map[string]any{"Kind": "extra", "extra": int64(9007199254740993)}, value.Extra)
	require.NoError(t, Decode(&value, map[string]any{"kind": "new"}))
	assert.Nil(t, value.Extra)
	assert.Equal(t, "new", value.Kind)
}

func TestDecodeClosedStructExactTagNames(t *testing.T) {
	type Nested struct {
		UserID string `ub:"userID"`
	}
	type Manifest struct {
		APIVersion string `ub:"apiVersion"`
		Ignored    string `ub:"-"`
		Nested     *Nested
		Timeout    time.Duration
		Ratio      float64
	}

	var got Manifest
	err := Decode(&got, map[string]any{
		"apiVersion": "v1",
		"nested":     map[string]any{"userID": "u-1"},
		"timeout":    "250ms",
		"ratio":      1.5,
	})
	require.NoError(t, err)
	assert.Equal(t, "v1", got.APIVersion)
	require.NotNil(t, got.Nested)
	assert.Equal(t, "u-1", got.Nested.UserID)
	assert.Equal(t, 250*time.Millisecond, got.Timeout)
	assert.Equal(t, 1.5, got.Ratio)

	var kebab Manifest
	err = Decode(&kebab, map[string]any{"api-version": "v1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid keys: api-version")

	var skipped Manifest
	err = Decode(&skipped, map[string]any{"ignored": "no"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid keys: ignored")
}
