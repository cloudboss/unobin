package cmdconfig

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/libraryapi"
	"github.com/cloudboss/unobin/pkg/resolve"
)

func TestProjectOptionsAndTestOverrides(t *testing.T) {
	origVersion := CLIVersion
	CLIVersion = func() string { return "v1.2.3" }
	t.Cleanup(func() { CLIVersion = origVersion })

	desc := &libraryapi.Descriptor{}
	restoreDesc := SetLibraryAPIDescriptorForTest(desc)
	restoreTags := SetDepsListTagsForTest(func(repo string) ([]string, error) {
		return []string{"v1.0.0"}, nil
	})
	restoreRemote := SetRemoteResolverForTest(func() (*resolve.RemoteResolver, error) {
		return nil, nil
	})
	restoreCompile := SetCompileResolverForTest(func(dir string) (resolve.Resolver, error) {
		return nil, nil
	})

	opts := ProjectOptions("stack/factory.ub", "/local/unobin")
	assert.Equal(t, "stack/factory.ub", opts.Path)
	assert.Equal(t, "/local/unobin", opts.ReplaceUnobin)
	assert.Equal(t, "v1.2.3", opts.UnobinVersion)
	assert.Same(t, desc, opts.LibraryAPIDescriptor)
	require.NotNil(t, opts.ListTags)
	tags, err := opts.ListTags("example.com/lib")
	require.NoError(t, err)
	assert.Equal(t, []string{"v1.0.0"}, tags)
	require.NotNil(t, opts.NewRemoteResolver)
	require.NotNil(t, opts.NewResolver)

	restoreCompile()
	restoreRemote()
	restoreTags()
	restoreDesc()

	assert.Nil(t, LibraryAPIDescriptor)
	assert.Nil(t, ListTags)
	assert.NotNil(t, NewResolver)
	assert.NotNil(t, NewRemoteResolver)
}
