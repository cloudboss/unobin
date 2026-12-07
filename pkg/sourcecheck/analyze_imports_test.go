package sourcecheck

import (
	"github.com/cloudboss/unobin/pkg/asset"
	"github.com/cloudboss/unobin/pkg/codegen"
	"github.com/cloudboss/unobin/pkg/golibrary"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/runtime"
)

// ImportAnalysis pairs AnalyzeProgram results with generated codegen outputs for tests.
type ImportAnalysis struct {
	Top                  []resolve.Resolution
	Libraries            map[string]*runtime.Library
	LibraryConfigSchemas map[string]runtime.LibraryConfigSchema
	GoImports            map[string]string
	GoModules            map[string]string
	UBImports            map[string]string
	UBPackages           map[string][]byte
	Assets               *asset.Collection
	RootAssetSetID       string
	Compatibility        *golibrary.CompatibilityContext
	LibraryMetadata      []golibrary.PackageMetadata
}

func AnalyzeImports(
	refs map[string]resolve.ImportRef,
	opts ImportAnalysisOptions,
) (*ImportAnalysis, error) {
	checked, err := AnalyzeProgram(refs, opts)
	if err != nil {
		return nil, err
	}
	generated := &codegen.GeneratedImports{
		GoImports: map[string]string{}, UBImports: map[string]string{},
		UBPackages: map[string][]byte{},
	}
	if opts.GeneratePackages {
		generated, err = codegen.GenerateImports(checked, opts.StackName)
		if err != nil {
			return nil, err
		}
	} else {
		for _, imported := range checked.Top {
			if imported.Kind == resolve.ResolutionGo {
				generated.GoImports[imported.LocalAlias] = imported.Path
			}
		}
	}
	return &ImportAnalysis{
		Top: checked.Top, Libraries: checked.Libraries,
		LibraryConfigSchemas: checked.LibraryConfigSchemas,
		GoImports:            generated.GoImports, GoModules: checked.GoModules,
		UBImports: generated.UBImports, UBPackages: generated.UBPackages,
		Assets: checked.Assets, RootAssetSetID: checked.RootAssetSetID,
		Compatibility: checked.Compatibility, LibraryMetadata: checked.LibraryMetadata,
	}, nil
}
