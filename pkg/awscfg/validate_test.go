package awscfg

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestConfigurationValidateAndNonPositiveDuration(t *testing.T) {
	zero := int64(0)
	neg := int64(-10)
	cases := []struct {
		name string
		cfg  *Configuration
	}{
		{
			name: "assume role zero duration",
			cfg:  &Configuration{AssumeRole: &AssumeRole{RoleArn: "arn:aws:iam::1:role/r", DurationSeconds: &zero}},
		},
		{
			name: "web identity negative duration",
			cfg: &Configuration{AssumeRoleWithWebIdentity: &AssumeRoleWithWebIdentity{
				RoleArn:              "arn:aws:iam::1:role/r",
				WebIdentityTokenFile: "/tmp/tok",
				DurationSeconds:      &neg,
			}},
		},
		{
			name: "zero max attempts",
			cfg:  &Configuration{MaxAttempts: &zero},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Error(t, tc.cfg.Validate())
			_, err := Load(context.Background(), tc.cfg)
			assert.Error(t, err)
		})
	}
}
