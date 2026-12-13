package local

import (
	"context"
	"errors"
	"fmt"

	"github.com/cloudboss/unobin/pkg/sdk/cfg"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
)

const (
	EnvKeyName = "env-key"
	NoopName   = "noop"
)

type EnvKeyConfig struct {
	EnvVar string
}

func (c *EnvKeyConfig) Validate() error {
	if c.EnvVar == "" {
		return errors.New("env-key encrypter: env-var is required")
	}
	return nil
}

func Types() []sdkencrypt.EncrypterType {
	return []sdkencrypt.EncrypterType{
		{
			Name:        EnvKeyName,
			Description: "AES-256-GCM with a base64 key read from an environment variable.",
			Configuration: &cfg.ConfigurationType[any]{
				Description: "Env-key encrypter configuration.",
				New:         func() any { return &EnvKeyConfig{} },
			},
			New: newEnvKey,
		},
		{
			Name: NoopName, Description: "No encryption; state is written as plaintext.",
			New: func(ctx context.Context, _ any, _ map[string]any) (sdkencrypt.Encrypter, error) {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				return Noop{}, nil
			},
		},
	}
}

func newEnvKey(
	ctx context.Context, config any, _ map[string]any,
) (sdkencrypt.Encrypter, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, ok := config.(*EnvKeyConfig)
	if !ok {
		return nil, fmt.Errorf("env-key encrypter: missing or wrong configuration (got %T)", config)
	}
	return NewEnvKey(c.EnvVar)
}
