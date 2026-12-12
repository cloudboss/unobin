package project

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/resolve"
	"github.com/cloudboss/unobin/pkg/sourcecheck"
)

func sourceCheckOptions(
	options Options,
	projectStart string,
	sourceDir string,
	reporter diagnostic.Reporter,
	guardUnobinImports bool,
) (sourcecheck.Options, error) {
	projectDir, err := sourceProjectDir(projectStart)
	if err != nil {
		return sourcecheck.Options{}, err
	}
	inputs, err := deps.ReadSourceInputs(os.DirFS(projectDir), options.ReplaceUnobin != "", nil)
	if err != nil {
		return sourcecheck.Options{}, err
	}
	replaceMap := inputs.Project.Replace
	replaceUnobinAbs, err := UnobinReplacement(projectDir, options.ReplaceUnobin, replaceMap)
	if err != nil {
		return sourcecheck.Options{}, err
	}
	compatibility, err := options.Compatibility(
		projectDir, inputs.Project, replaceUnobinAbs)
	if err != nil {
		return sourcecheck.Options{}, err
	}
	resolver, err := options.NewResolver(projectDir)
	if err != nil {
		return sourcecheck.Options{}, err
	}
	if guardUnobinImports {
		resolver = WrapUnobinImportGuard(resolver)
	}
	resolver = WrapProjectLockSources(resolver, inputs.Lock)
	resolver, err = WrapReplaces(resolver, projectDir, options.ReplaceUnobin, replaceMap)
	if err != nil {
		return sourcecheck.Options{}, err
	}
	schemaRoots := UnobinSchemaRoots(
		options.toolOutput(), replaceUnobinAbs, options.UnobinVersion)
	return sourcecheck.Options{
		ProjectDir:  projectDir,
		Source:      sourceForProjectDir(projectDir, sourceDir),
		Resolver:    resolver,
		Versions:    inputs.Versions,
		SchemaCache: sourcecheck.NewSchemaCacheWithCompatibility(compatibility, schemaRoots...),
		Reporter:    reporter,
	}, nil
}

func sourceForDir(path string) *resolve.Source {
	return &resolve.Source{FS: os.DirFS(path), Path: path}
}

func sourceForProjectDir(projectDir, sourceDir string) *resolve.Source {
	absoluteSourceDir, err := filepath.Abs(sourceDir)
	if err != nil {
		return sourceForDir(sourceDir)
	}
	source := sourceForDir(absoluteSourceDir)
	relative, ok := relativeProjectPath(projectDir, absoluteSourceDir)
	if !ok {
		return source
	}
	if relative == "." {
		relative = ""
	}
	source.ProjectFS = os.DirFS(projectDir)
	source.ProjectPath = projectDir
	source.PackageSubdir = filepath.ToSlash(relative)
	return source
}

func sourceFileForProject(projectDir, sourcePath string) syntax.SourceFileSpec {
	spec := syntax.SourceFileSpec{
		PackageRelPath: filepath.ToSlash(filepath.Base(sourcePath)),
	}
	absoluteSourcePath, err := filepath.Abs(sourcePath)
	if err != nil {
		return spec
	}
	if relative, ok := relativeProjectPath(projectDir, absoluteSourcePath); ok {
		spec.ProjectRelPath = filepath.ToSlash(relative)
	}
	return spec
}

func relativeProjectPath(projectDir, path string) (string, bool) {
	if projectDir == "" {
		return "", false
	}
	relative, err := filepath.Rel(projectDir, path)
	if err != nil || relative == ".." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", false
	}
	return relative, true
}

func sourceProjectDir(sourceDir string) (string, error) {
	projectDir, err := deps.FindProjectDir(sourceDir)
	if err == nil {
		return projectDir, nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		abs, absErr := filepath.Abs(sourceDir)
		if absErr != nil {
			return sourceDir, nil
		}
		return abs, nil
	}
	return "", err
}
