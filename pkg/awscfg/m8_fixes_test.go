package awscfg

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadOptionsRejectsNonPositiveMaxAttempts(t *testing.T) {
	for _, n := range []int64{0, -1} {
		v := n
		_, err := loadOptions(&Configuration{MaxAttempts: &v})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "max-attempts must be positive")
	}
}
