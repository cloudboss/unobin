package cfg

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfigurationTypeNewReturnsFreshInstance(t *testing.T) {
	type Configuration struct {
		Region  String
		Profile *String
	}
	ct := &ConfigurationType[any]{
		Description: "AWS configuration",
		New: func() any {
			return &Configuration{
				Profile: &String{Default: "default"},
			}
		},
	}

	first := ct.New().(*Configuration)
	first.Region.Value = "us-east-1"

	second := ct.New().(*Configuration)
	require.Empty(t, second.Region.Value, "New must hand back a fresh instance each call")
	require.Equal(t, "default", second.Profile.Default)
}

func TestConfigurationTypeEmptyIgnoresUnexportedAndSkippedFields(t *testing.T) {
	type HiddenOnly struct {
		internal string
		Skipped  string `ub:"-"`
	}
	type RemainOnly struct {
		Extra map[string]any `ub:",remain"`
	}
	type Active struct {
		Region String
	}

	hidden := &ConfigurationType[*HiddenOnly]{
		New: func() *HiddenOnly { return &HiddenOnly{internal: "ignored"} },
	}
	remain := &ConfigurationType[*RemainOnly]{New: func() *RemainOnly { return &RemainOnly{} }}
	active := &ConfigurationType[*Active]{New: func() *Active { return &Active{} }}

	require.Equal(t, "ignored", hidden.New().internal)
	require.True(t, hidden.Empty())
	require.False(t, remain.Empty())
	require.False(t, active.Empty())
}
