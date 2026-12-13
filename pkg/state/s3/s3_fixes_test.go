package s3

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	localencrypt "github.com/cloudboss/unobin/pkg/encrypters/local"
)

func TestNewStorePrefixValidationAndSanitization(t *testing.T) {
	client := &s3.Client{}
	_, err := NewStore(client, "bkt", "../escape", "", "fac", "dev", localencrypt.Noop{})
	require.Error(t, err)

	store, err := NewStore(client, "bkt", "/prod/sub/", "", "fac", "dev", localencrypt.Noop{})
	require.NoError(t, err)
	assert.Equal(t, "prod/sub/fac/dev/current", store.key("current"))
}

func TestS3LockUnlockRejectsMissingETag(t *testing.T) {
	l := &s3Lock{store: &Store{Bucket: "bkt"}, key: "fac/dev/lock", etag: ""}
	require.Error(t, l.Unlock(t.Context()))
}
