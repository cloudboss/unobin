package gcpcfg

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTimeoutRejectsNonPositiveDuration(t *testing.T) {
	for _, raw := range []string{"0s", "-10s"} {
		v := raw
		_, err := (&Configuration{RequestTimeout: &v}).Timeout()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "request-timeout must be positive")
	}
}
