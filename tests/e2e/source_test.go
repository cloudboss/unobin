package e2e

import (
	"github.com/cloudboss/unobin/internal/cmdconfig"
	"github.com/cloudboss/unobin/pkg/libraryapi"
	"path/filepath"
	"testing"

	"github.com/cloudboss/unobin/pkg/e2etest"
)

func TestSourceCases(t *testing.T) {
	e2etest.RunSourceCases(t, "testdata/source-cases",
		e2etest.WithUnobinDir(filepath.Join("..", "..")),
		e2etest.WithSourceDirectory("modules/e2elib", "testdata/modules/e2elib"),
	)
	t.Run("library-api", func(t *testing.T) {
		descriptor := libraryapi.Descriptor{
			FormatVersion: 1, ImplementedAPIs: []string{"1.1"}, GeneratorAPI: "1.1",
		}
		t.Cleanup(cmdconfig.SetLibraryAPIDescriptorForTest(&descriptor))
		e2etest.RunSourceCases(t, "testdata/ub/library-api/valid",
			e2etest.WithUnobinDir(filepath.Join("..", "..")),
		)
	})
}
