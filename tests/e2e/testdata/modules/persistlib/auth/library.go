package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cloudboss/unobin/pkg/defaults"
	ubruntime "github.com/cloudboss/unobin/pkg/runtime"
)

func Library() *ubruntime.Library {
	return &ubruntime.Library{
		Compatibility: ubruntime.LibraryCompatibility{RequiredAPI: "1.0"},
		Name:          "persistauth",
		Description:   "Auth fixture library for compiled persistence e2e tests.",
		DataSources: map[string]ubruntime.DataSourceRegistration{
			"token": ubruntime.MakeDataSource[Token, *TokenOutput, ubruntime.NoConfig](),
		},
	}
}

type Token struct {
	Key         string
	CounterFile string `ub:"counter-file"`
	Static      bool
}

func (t Token) Defaults() []defaults.Default {
	return []defaults.Default{
		defaults.Value(t.CounterFile, ".auth-counter"),
		defaults.Value(t.Static, false),
	}
}

type TokenOutput struct {
	Secret string
}

func (t *Token) Read(_ context.Context, _ ubruntime.NoConfig) (*TokenOutput, error) {
	if t.Static {
		return &TokenOutput{Secret: "secret-" + t.Key + "-static"}, nil
	}
	seq, err := nextCounter(t.CounterFile)
	if err != nil {
		return nil, err
	}
	return &TokenOutput{Secret: fmt.Sprintf("secret-%s-%d", t.Key, seq)}, nil
}

func nextCounter(path string) (int, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return 0, err
	}
	n := 0
	raw, err := os.ReadFile(path)
	if err == nil {
		parsed, convErr := strconv.Atoi(strings.TrimSpace(string(raw)))
		if convErr != nil {
			return 0, convErr
		}
		n = parsed
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	n++
	if err := os.WriteFile(path, []byte(strconv.Itoa(n)+"\n"), 0o600); err != nil {
		return 0, err
	}
	return n, nil
}
