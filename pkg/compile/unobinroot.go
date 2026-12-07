package compile

import (
	"io"

	"github.com/cloudboss/unobin/pkg/goschema"
	"github.com/cloudboss/unobin/pkg/project"
)

// UnobinSchemaRoots returns the module roots schema extraction should
// read beyond a library's own.
func UnobinSchemaRoots(stderr io.Writer, replaceUnobin, version string) []goschema.ModuleRoot {
	return project.UnobinSchemaRoots(stderr, replaceUnobin, version)
}
