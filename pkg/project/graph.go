package project

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/cloudboss/unobin/pkg/check"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sourcecheck"
)

func SourceGraph(
	options Options,
	reporter diagnostic.Reporter,
) (*runtime.DAG, string, error) {
	if options.NewResolver == nil {
		options.NewResolver = NewProjectResolver
	}
	stackPath, err := FactorySourcePath(options.Path)
	if err != nil {
		return nil, "", err
	}
	src, err := os.ReadFile(stackPath)
	if err != nil {
		return nil, "", err
	}
	sf, _, err := ParseFactorySyntaxSource(stackPath, src)
	if err != nil {
		return nil, "", err
	}

	refs, errs := resolve.ExtractSyntaxBodyImports(sf.Factory.Body)
	if len(errs) > 0 {
		return nil, "", errors.Join(errs...)
	}

	sourceDir := filepath.Dir(stackPath)
	opts, err := sourceCheckOptions(options, sourceDir, sourceDir, reporter, false)
	if err != nil {
		return nil, "", err
	}
	analysis, err := sourcecheck.AnalyzeProgram(refs, sourcecheck.ImportAnalysisOptions{
		Resolver:       opts.Resolver,
		Versions:       opts.Versions,
		Reporter:       reporter,
		SchemaCache:    opts.SchemaCache,
		Body:           &sf.Factory.Body,
		RootSourceFile: sourceFileForProject(opts.ProjectDir, stackPath),
		Source:         opts.Source,
	})
	if err != nil {
		return nil, "", err
	}
	libs := analysis.Libraries
	checker := check.NewSyntaxWithLibraryConfigSchemas(
		sf.Factory.Body,
		libs,
		analysis.LibraryConfigSchemas,
		analysis.Assets.Catalog(),
		analysis.RootAssetSetID,
	)
	if errs := checker.References(nil); errs.Len() > 0 {
		return nil, "", errs.Err()
	}
	return checker.DAG(), DeriveStackName(stackPath), nil
}
