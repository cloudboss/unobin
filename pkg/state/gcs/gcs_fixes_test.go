package gcs

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	localencrypt "github.com/cloudboss/unobin/pkg/encrypters/local"
)

type stubGCSClient struct{}

func (stubGCSClient) getObject(context.Context, string) ([]byte, error) { return nil, errNotFound }
func (stubGCSClient) headObject(context.Context, string) (objectInfo, error) {
	return objectInfo{}, errNotFound
}
func (stubGCSClient) putObject(context.Context, string, []byte, putOptions) (objectInfo, error) {
	return objectInfo{}, nil
}
func (stubGCSClient) deleteObject(context.Context, string, deleteOptions) error { return nil }
func (stubGCSClient) listObjects(context.Context, string) ([]objectInfo, error) { return nil, nil }

func TestNewStorePrefixValidationAndSanitization(t *testing.T) {
	client := stubGCSClient{}
	_, err := NewStore(client, "bkt", "../escape", "", "fac", "dev", localencrypt.Noop{})
	require.Error(t, err)

	store, err := NewStore(client, "bkt", "/prod/sub/", "", "fac", "dev", localencrypt.Noop{})
	require.NoError(t, err)
	assert.Equal(t, "prod/sub/fac/dev/current", store.key("current"))
}

func TestGCSLockUnlockRejectsZeroGeneration(t *testing.T) {
	l := &gcsLock{store: &Store{Bucket: "bkt"}, key: "fac/dev/lock", generation: 0}
	require.Error(t, l.Unlock())
}
