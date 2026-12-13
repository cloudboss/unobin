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
	require.Error(t, l.Unlock(t.Context()))
}

type cancelCheckingGCSClient struct {
	stubGCSClient
}

func (cancelCheckingGCSClient) getObject(ctx context.Context, _ string) ([]byte, error) {
	return nil, ctx.Err()
}

func (cancelCheckingGCSClient) putObject(
	ctx context.Context, _ string, _ []byte, _ putOptions,
) (objectInfo, error) {
	return objectInfo{}, ctx.Err()
}

func TestGCSStoreLockHonorsCanceledContext(t *testing.T) {
	store, err := NewStore(
		cancelCheckingGCSClient{}, "bkt", "pref", "", "fac", "dev", localencrypt.Noop{},
	)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err = store.Lock(ctx)
	require.ErrorIs(t, err, context.Canceled)
}
