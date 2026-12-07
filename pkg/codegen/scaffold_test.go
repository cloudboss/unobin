package codegen

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateUblibraryTypeName(t *testing.T) {
	for _, valid := range []string{"web-app", "vpc2", "Cluster", "a-b-c"} {
		t.Run("valid_"+valid, func(t *testing.T) {
			require.NoError(t, validateUblibraryTypeName(valid))
		})
	}
	for _, invalid := range []string{
		"",
		"factory",
		"main",
		"project",
		"project-lock",
		"a/b",
		`a\b`,
		"foo: bar",
		"foo bar",
		"123abc",
		"-leading",
		"trailing-",
		"double--dash",
		"bad.name",
		"bad_name",
		"@meta",
		"true",
		"null",
	} {
		t.Run("invalid_"+invalid, func(t *testing.T) {
			require.Error(t, validateUblibraryTypeName(invalid))
		})
	}
}
