// Package compile turns factory source into a buildable Go module: it
// parses and validates the factory, resolves its imports, reads each Go
// library's schema, runs the compile-time checks, generates main.go
// and one package per UB library, and optionally runs `go build`. The
// CLI's compile command is a thin flag layer over Run.
package compile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/mod/modfile"

	"github.com/cloudboss/unobin/pkg/check"
	"github.com/cloudboss/unobin/pkg/codegen"
	"github.com/cloudboss/unobin/pkg/deps"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/filechange"
	"github.com/cloudboss/unobin/pkg/golibrary"
	"github.com/cloudboss/unobin/pkg/goschema"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/parse"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/libraryapi"
	"github.com/cloudboss/unobin/pkg/program"
	projectpkg "github.com/cloudboss/unobin/pkg/project"
	"github.com/cloudboss/unobin/pkg/resolve"
	ubruntime "github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sourcecheck"
	"github.com/cloudboss/unobin/pkg/toolchain"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

// Options configures one compile run.
type Options struct {
	// FactoryPath is the factory source file or directory to compile.
	FactoryPath string
	// OutDir receives main.go, go.mod, and the generated UB-library
	// packages; `-` streams main.go to Stdout instead.
	OutDir string
	// StackName overrides the stack name; empty derives it from the
	// factory file's parent directory.
	StackName string
	// LibraryPath is the library-path identity to embed in the binary.
	LibraryPath string
	// GoVersion is the toolchain version the generated go.mod declares.
	GoVersion string
	// Version is the release version stamped into the built binary.
	Version string
	// CLIVersion is the compiling CLI's own version; the generated
	// go.mod pins unobin to it so the factory links the runtime its
	// compile checks ran with. "dev" requires a replace.
	CLIVersion string
	// LibraryAPIDescriptor overrides the contract for in-process tests.
	LibraryAPIDescriptor *libraryapi.Descriptor
	// ReplaceUnobin substitutes a local path for the unobin repository.
	ReplaceUnobin string
	// ReplaceGoModules maps a Go module path to the local path that
	// serves it, for both the import resolver and the generated go.mod.
	ReplaceGoModules map[string]string
	// Build runs `go build` in OutDir after writing the source.
	Build        bool
	BuildProfile program.BuildProfile
	// NewResolver constructs the import resolver for a project root;
	// nil uses NewProjectResolver.
	NewResolver func(projectDir string) (resolve.Resolver, error)
	// Stdout and Stderr receive the run's output; nil defaults to the
	// process streams.
	Stdout io.Writer
	Stderr io.Writer
	// Reporter receives warnings and notices. Nil preserves text output.
	Reporter diagnostic.Reporter
	// TypeObserver, when set, receives every expression the stack's
	// type checks infer, with its type. The residual-Unknown harness
	// uses it; nil compiles without recording.
	TypeObserver func(e lang.Expr, t typecheck.Type)
}

type Result struct {
	FactoryName     string
	Version         string
	ContentRevision string
	LibraryPath     string
	SourcePath      string
	ProjectDir      string
	OutputDir       string
	MainGoPath      string
	GoModPath       string
	AssetsPath      string
	Built           bool
	BinaryPath      string
	Files           []filechange.Change
}

func RunResult(opts Options) (*Result, error) {
	var result *Result
	err := run(opts, &result)
	attempted := result != nil && len(result.Files) > 0
	if result != nil {
		var composeErr error
		result.Files, composeErr = filechange.Compose(result.Files)
		err = errors.Join(err, composeErr)
	}
	if err != nil && !attempted {
		return nil, err
	}
	return result, err
}

// Run compiles a factory per the options.
func Run(opts Options) error {
	_, err := RunResult(opts)
	return err
}

func (o Options) stdout() io.Writer {
	if o.Stdout != nil {
		return o.Stdout
	}
	return os.Stdout
}

func (o Options) stderr() io.Writer {
	if o.Stderr != nil {
		return o.Stderr
	}
	return os.Stderr
}

func (o Options) reporter() diagnostic.Reporter {
	if o.Reporter != nil {
		return o.Reporter
	}
	return compileTextReporter{out: o.stderr()}
}

type compileTextReporter struct {
	out io.Writer
}

func (r compileTextReporter) Report(d diagnostic.Diagnostic) {
	if d.Code == "unobin.compile.built" {
		_, _ = fmt.Fprintln(r.out, d.Message)
		return
	}
	if d.Code == "unobin.compile.go-tool-output" {
		_, _ = fmt.Fprint(r.out, d.Message)
		return
	}
	_ = diagnostic.WriteText(r.out, d)
}

// ParseFactorySyntaxSource parses source and returns typed source plus source metadata.
func ParseFactorySyntaxSource(
	path string,
	src []byte,
) (*syntax.File, syntax.SourceFileSpec, error) {
	return projectpkg.ParseFactorySyntaxSource(path, src)
}

func rootFactorySourceSpec(
	factoryPath string,
	projectDir string,
	libraryPath string,
	src []byte,
) syntax.SourceFileSpec {
	projectRelPath := projectRelativePath(projectDir, factoryPath)
	displayPath := projectRelPath
	if libraryPath != "" {
		displayPath = fmt.Sprintf("%s (%s)", libraryPath, projectRelPath)
	}
	return syntax.SourceFileSpec{
		DisplayPath:    displayPath,
		LibraryPath:    libraryPath,
		ProjectRelPath: projectRelPath,
		LineStarts:     parse.LineStarts(src),
	}
}

func rootResolveSource(projectDir, sourceDir string) *resolve.Source {
	packageSubdir := projectRelativePath(projectDir, sourceDir)
	if packageSubdir == "." {
		packageSubdir = ""
	}
	return &resolve.Source{
		FS:            os.DirFS(sourceDir),
		Path:          sourceDir,
		ProjectFS:     os.DirFS(projectDir),
		ProjectPath:   projectDir,
		PackageSubdir: packageSubdir,
	}
}

func projectRelativePath(projectDir, path string) string {
	if projectDir != "" {
		if rel, err := filepath.Rel(projectDir, path); err == nil && rel != ".." &&
			!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(filepath.Clean(path))
}

// FactorySourcePath returns the factory source file named by path.
func FactorySourcePath(path string) (string, error) {
	return projectpkg.FactorySourcePath(path)
}

func run(opts Options, resultOut **Result) error {
	if opts.OutDir == "" {
		return errors.New("--out is required (use `-` for stdout)")
	}
	profile, err := program.ParseBuildProfile(string(opts.BuildProfile))
	if err != nil {
		return fmt.Errorf("compile: %w", err)
	}
	opts.BuildProfile = profile
	factoryPath, err := FactorySourcePath(opts.FactoryPath)
	if err != nil {
		return err
	}
	src, err := os.ReadFile(factoryPath)
	if err != nil {
		return err
	}
	sf, _, err := ParseFactorySyntaxSource(factoryPath, src)
	if err != nil {
		return err
	}

	refs, errs := resolve.ExtractSyntaxBodyImports(sf.Factory.Body)
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	name := opts.StackName
	if name == "" {
		name = DeriveStackName(factoryPath)
	}
	if opts.Build {
		if err := validateBinaryName(name); err != nil {
			return err
		}
	}

	var replaceUnobinAbs string
	coreReplacement := opts.ReplaceUnobin
	if local := opts.ReplaceGoModules[toolchain.UnobinModulePath]; local != "" {
		coreReplacement = local
	}
	if coreReplacement != "" {
		abs, err := filepath.Abs(coreReplacement)
		if err != nil {
			return err
		}
		replaceUnobinAbs = abs
	}

	absoluteFactoryPath, err := filepath.Abs(factoryPath)
	if err != nil {
		return err
	}
	sourceDir := filepath.Dir(absoluteFactoryPath)
	projectDir, err := projectRoot(sourceDir)
	if err != nil {
		return err
	}
	factorySource := rootFactorySourceSpec(factoryPath, projectDir, opts.LibraryPath, src)
	factorySource.ProjectRelPath = projectRelativePath(projectDir, absoluteFactoryPath)
	rootSource := rootResolveSource(projectDir, sourceDir)
	rootSource.LocalPath = filepath.Dir(factoryPath)
	project, err := readProject(projectDir)
	if err != nil {
		return err
	}
	var replaceMap map[deps.Dependency]string
	if project != nil {
		if err := deps.CheckReplacementSentinels(project); err != nil {
			return err
		}
		replaceMap = project.Replace
	}
	if replaceUnobinAbs == "" {
		if local, ok := replaceMap[deps.Dependency{URL: toolchain.UnobinModulePath}]; ok {
			abs, err := absReplacePath(projectDir, local)
			if err != nil {
				return err
			}
			replaceUnobinAbs = abs
		}
	}

	compatibilityOptions := golibrary.CompatibilityOptions{
		Descriptor: opts.LibraryAPIDescriptor, UnobinVersion: opts.CLIVersion,
		CoreReplacement: replaceUnobinAbs, ProjectFile: filepath.Join(projectDir, deps.ProjectFileName),
	}
	if project != nil {
		compatibilityOptions.ToolchainPin = project.UnobinVersion
	}
	compatibility, err := golibrary.NewCompatibilityContext(compatibilityOptions)
	if err != nil {
		return err
	}

	// The generated go.mod requires unobin at this CLI's own version, so
	// the runtime a factory links is the one its compile checks ran
	// with. A development build has no version to pin; the replace is
	// what supplies the runtime then, and the requirement stays at the
	// placeholder the replace serves.
	unobinVersion := opts.CLIVersion
	if unobinVersion == "dev" {
		unobinVersion = replacedVersion
	}

	// The project's unobin-version line pins which CLI compiles the
	// project. A replaced unobin runs the replacement no matter what
	// the line says, so it proceeds with a notice instead.
	if project != nil && project.UnobinVersion != "" {
		if replaceUnobinAbs != "" {
			diagnostic.Report(opts.reporter(), diagnostic.Diagnostic{
				Code:     "unobin.compile.replaced-toolchain",
				Severity: diagnostic.SeverityInfo,
				Message: fmt.Sprintf(
					"the project pins unobin %s; the replacement at %s runs instead",
					project.UnobinVersion,
					replaceUnobinAbs,
				),
			})
		}
	}

	schemas := NewSchemaCacheWithCompatibility(compatibility,
		UnobinSchemaRoots(opts.stderr(), replaceUnobinAbs, unobinVersion)...)

	projectLock, err := readProjectLock(projectDir)
	if err != nil {
		return err
	}

	newResolver := opts.NewResolver
	if newResolver == nil {
		newResolver = NewProjectResolver
	}
	resolver, err := newResolver(projectDir)
	if err != nil {
		return err
	}
	// The guard sits under every replace layer, so a replaced import
	// never reaches it and an unreplaced one is refused.
	resolver = projectpkg.WrapUnobinImportGuard(resolver)
	resolver = WrapProjectLockSources(resolver, projectLock)
	resolver, err = WrapReplaces(resolver, projectDir, replaceUnobinAbs, replaceMap)
	if err != nil {
		return err
	}
	resolver, err = projectpkg.WrapGoModuleReplaces(resolver, opts.ReplaceGoModules)
	if err != nil {
		return err
	}

	repoVersions, err := repoVersions(projectLock)
	if err != nil {
		return err
	}
	repoVersions = withReplacedVersions(
		repoVersions, replaceUnobinAbs != "", replaceMap, opts.ReplaceGoModules)
	generatedOutputPath := ""
	if opts.OutDir != "-" {
		generatedOutputPath = opts.OutDir
	}
	analysis, err := sourcecheck.AnalyzeProgram(refs, sourcecheck.ImportAnalysisOptions{
		Resolver:                resolver,
		Versions:                repoVersions,
		SchemaCache:             schemas,
		Reporter:                opts.reporter(),
		StackName:               name,
		ValidateCompositeBodies: true,
		Body:                    &sf.Factory.Body,
		Source:                  rootSource,
		RootSourceFile:          factorySource,
		GeneratedOutputPath:     generatedOutputPath,
	})
	if err != nil {
		return err
	}
	assetCatalog := analysis.Assets.Catalog()
	hasAssets := len(assetCatalog.Sets()) > 0

	goConstraints := make(map[string]map[string][]lang.ConstraintSpec, len(analysis.Top))
	goDefaults := make(map[string]map[string][]lang.DefaultSpec, len(analysis.Top))
	goSchemas := make(map[string]*ubruntime.LibrarySchema, len(analysis.Top))
	libs := analysis.Libraries
	for _, res := range analysis.Top {
		if res.Kind != resolve.ResolutionGo {
			continue
		}
		schema := libs[res.LocalAlias].Schema
		goSchemas[res.LocalAlias] = schema
		if c := program.ConstraintsFromSchema(schema); len(c) > 0 {
			goConstraints[res.LocalAlias] = c
		}
		if d := program.DefaultsFromSchema(schema); len(d) > 0 {
			goDefaults[res.LocalAlias] = d
		}
	}
	// Embed only the specs for types the factory declares; a node hits
	// the rules and defaults for its own type alone, so an imported
	// library's other types are dead weight in the generated code.
	used := program.UsedSyntaxLibraryTypes(sf.Factory.Body)
	pruneUnusedSpecs(goConstraints, used)
	pruneUnusedSpecs(goDefaults, used)
	pruneUnusedSchemas(goSchemas, used)
	checker := check.NewSyntaxWithLibraryConfigSchemas(
		sf.Factory.Body,
		libs,
		analysis.LibraryConfigSchemas,
		assetCatalog,
		analysis.RootAssetSetID,
	)
	if errs := checker.References(opts.TypeObserver); errs.Len() > 0 {
		return errs.Err()
	}
	if errs := checker.LiteralConstraints(); errs.Len() > 0 {
		return errs.Err()
	}
	if errs := checker.ForEachNesting(); errs.Len() > 0 {
		return errs.Err()
	}

	generatedImports, err := codegen.GenerateImports(analysis, name)
	if err != nil {
		return err
	}
	var assetBundle []byte
	if hasAssets {
		assetBundle, err = analysis.Assets.Encode()
		if err != nil {
			return err
		}
	}

	generatedFactoryBody := sf.Factory.Body
	generatedFactoryBody.Assets = nil
	in := codegen.Input{
		BuildProfile:   opts.BuildProfile,
		FactoryBody:    generatedFactoryBody,
		FactorySource:  factorySource,
		LibraryPath:    opts.LibraryPath,
		FactoryName:    name,
		AssetBundle:    assetBundle,
		HasAssets:      hasAssets,
		RootAssetSetID: analysis.RootAssetSetID,
		GoImports:      generatedImports.GoImports,
		GoModules:      analysis.GoModules,
		UBImports:      generatedImports.UBImports,
		UBPackages:     generatedImports.UBPackages,
		GoConstraints:  goConstraints,
		GoDefaults:     goDefaults,
		GoSchemas:      goSchemas,
		LibraryConfigSchemas: schemaOnlyLibraryConfigSchemas(
			sf.Factory.Body,
			analysis.LibraryConfigSchemas,
		),
	}
	result := &Result{
		FactoryName: name, Version: opts.Version, LibraryPath: opts.LibraryPath,
		SourcePath: factoryPath, ProjectDir: projectDir, OutputDir: opts.OutDir,
		Files: []filechange.Change{},
	}
	if opts.OutDir != "-" {
		result.MainGoPath = filepath.Join(opts.OutDir, "main.go")
		result.GoModPath = filepath.Join(opts.OutDir, "go.mod")
		if hasAssets {
			result.AssetsPath = filepath.Join(opts.OutDir, "factory.assets")
		}
	}
	*resultOut = result

	if opts.OutDir == "-" {
		if hasAssets {
			return errors.New(
				"compile: cannot stream generated source to stdout when assets are declared")
		}
		if len(generatedImports.UBPackages) > 0 {
			return errors.New("compile: cannot stream to stdout when UB libraries are imported")
		}
		out, err := codegen.Generate(in)
		if err != nil {
			return err
		}
		_, err = opts.stdout().Write(out)
		return err
	}

	replaces := codegen.Replaces{}
	if err := addProjectReplaces(replaces, projectDir, replaceMap, analysis.GoModules); err != nil {
		return err
	}
	if err := mergeGoModuleReplaces(replaces, opts.ReplaceGoModules); err != nil {
		return err
	}
	if replaceUnobinAbs != "" {
		replaces[toolchain.UnobinModulePath] = replaceUnobinAbs
	}

	changes, err := codegen.WriteSource(opts.OutDir, in,
		opts.GoVersion, unobinVersion, analysis.GoModules, replaces)
	result.Files = append(result.Files, changes...)
	if err != nil {
		return err
	}
	if opts.Build {
		buildResult, err := runGoBuild(
			opts.stdout(), opts.stderr(), opts.reporter(),
			opts.OutDir, name, opts.Version, unobinVersion,
			analysis.Compatibility, analysis.LibraryMetadata,
		)
		result.Files = append(result.Files, buildResult.Files...)
		result.ContentRevision = buildResult.ContentRevision
		if err != nil {
			return err
		}
		result.Built = true
		result.BinaryPath = filepath.Join(opts.OutDir, name)
	}
	return nil
}

// decideSelectedUnobin reads `go list -m` output for the unobin module
// after tidy and decides whether the build may proceed. A replaced
// module is the development escape: the build proceeds and the notice
// says the binary runs the replacement. Otherwise the selected version
// must equal the version this CLI pinned; a dependency's go.mod can
// raise the selection above it, and that build would link a runtime
// the compile checks never saw.
func decideSelectedUnobin(listOutput, expected string) (string, error) {
	fields := strings.Fields(listOutput)
	if len(fields) == 0 {
		return "", fmt.Errorf("cannot read the selected version of %s", toolchain.UnobinModulePath)
	}
	selected := fields[0]
	if len(fields) > 1 && fields[1] == "replaced" {
		return fmt.Sprintf(
			"%s is replaced; the factory runs the replacement, not %s",
			toolchain.UnobinModulePath, expected), nil
	}
	if selected != expected {
		return "", fmt.Errorf(
			"the build selected %s %s but this unobin is %s; a dependency requires"+
				" the newer runtime, so upgrade unobin to %s or replace the repo locally",
			toolchain.UnobinModulePath, selected, expected, selected)
	}
	return "", nil
}

type goBuildResult struct {
	ContentRevision string
	Files           []filechange.Change
}

func runGoBuild(
	stdout io.Writer,
	stderr io.Writer,
	reporter diagnostic.Reporter,
	dir string,
	binaryName string,
	version string,
	expectedUnobin string,
	compatibility *golibrary.CompatibilityContext,
	manifest []golibrary.PackageMetadata,
) (goBuildResult, error) {
	result := goBuildResult{Files: []filechange.Change{}}
	goBin, err := toolchain.Ensure(stderr)
	if err != nil {
		return result, err
	}

	tidy := exec.Command(goBin, "mod", "tidy")
	tidy.Dir = dir
	tidy.Stdout = stdout
	tidy.Stderr = stderr
	changes, err := filechange.Observe([]string{
		filepath.Join(dir, "go.mod"),
		filepath.Join(dir, "go.sum"),
	}, tidy.Run)
	result.Files = append(result.Files, changes...)
	if err != nil {
		return result, diagnostic.Context("go mod tidy failed", err)
	}

	if err := verifySelectedBuildModules(
		reporter, goBin, dir, expectedUnobin, compatibility, manifest,
	); err != nil {
		return result, err
	}

	inputs, err := readBuildInputs(goBin, dir)
	if err != nil {
		return result, err
	}
	revision := inputs.Revision
	result.ContentRevision = revision

	ldflags := formatBuildLDFlags(version, revision, expectedUnobin)
	changes, err = publishCheckedBinary(dir, binaryName, func(staged string) error {
		build := exec.Command(
			goBin, "build", "-buildvcs=false", "-ldflags", ldflags, "-o", staged, ".")
		build.Dir = dir
		build.Stdout = stdout
		build.Stderr = stderr
		if err := build.Run(); err != nil {
			return diagnostic.Context("go build failed", err)
		}
		return nil
	}, func() error { return inputs.verify(goBin, dir) })
	result.Files = append(result.Files, changes...)
	if err != nil {
		return result, err
	}
	diagnostic.Report(reporter, diagnostic.Diagnostic{
		Code:     "unobin.compile.built",
		Severity: diagnostic.SeverityInfo,
		Message: fmt.Sprintf(
			"Built %s %s (content-revision %s)", binaryName, version, revision,
		),
	})
	return result, nil
}

func formatBuildLDFlags(version, revision, unobinVersion string) string {
	return fmt.Sprintf("-X %s -X %s -X %s",
		quoteLDFlagArg("main.factoryVersion="+version),
		quoteLDFlagArg("main.contentRevision="+revision),
		quoteLDFlagArg("main.unobinVersion="+unobinVersion),
	)
}

func quoteLDFlagArg(s string) string {
	needsQuote := s == ""
	for _, r := range s {
		if unicode.IsSpace(r) || r == '\'' || r == '"' || r == '\\' {
			needsQuote = true
			break
		}
	}
	if !needsQuote {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// ProjectLockVersions reads dependency project-lock from dir and returns each repository's
// version, or nil when no project-lock is present.
func ProjectLockVersions(dir string) (map[string]string, error) {
	return projectpkg.ProjectLockVersions(dir)
}

func readProjectLock(dir string) (*deps.ProjectLock, error) {
	projectLock, err := deps.ReadProjectLock(os.DirFS(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return projectLock, nil
}

func repoVersions(projectLock *deps.ProjectLock) (map[string]string, error) {
	if projectLock == nil {
		return nil, nil
	}
	return projectLock.RepoVersions()
}

// NewProjectResolver returns the resolver compile uses to fetch import
// sources: a local resolver for relative paths and a remote resolver
// for everything else.
func NewProjectResolver(projectDir string) (resolve.Resolver, error) {
	return projectpkg.NewProjectResolver(projectDir)
}

// WrapProjectLockSources reads remote Go and UB imports by commit and verifies UB hashes.
func WrapProjectLockSources(
	resolver resolve.Resolver,
	projectLock *deps.ProjectLock,
) resolve.Resolver {
	return projectpkg.WrapProjectLockSources(resolver, projectLock)
}

// replacedVersion is the placeholder version for a replaced dependency
// in the generated go.mod; the replace directive serves it from a local
// path, so the version is never used to fetch anything.
const replacedVersion = deps.ReplacementSentinel

// WrapReplaces wraps resolver so that a replaced unobin and each
// project replace entry resolve to a local directory instead of
// fetching. Replace paths are taken relative to root.
func WrapReplaces(
	resolver resolve.Resolver, root, replaceUnobin string, replace map[deps.Dependency]string,
) (resolve.Resolver, error) {
	return projectpkg.WrapReplaces(resolver, root, replaceUnobin, replace)
}

func wrapGoModuleReplaces(
	resolver resolve.Resolver,
	replaceGoModules map[string]string,
) (resolve.Resolver, error) {
	return projectpkg.WrapGoModuleReplaces(resolver, replaceGoModules)
}

func mergeGoModuleReplaces(replaces codegen.Replaces, replaceGoModules map[string]string) error {
	for _, modulePath := range slices.Sorted(maps.Keys(replaceGoModules)) {
		abs, err := filepath.Abs(replaceGoModules[modulePath])
		if err != nil {
			return err
		}
		replaces[modulePath] = abs
	}
	return nil
}

func projectRoot(dir string) (string, error) {
	root, err := deps.FindProjectDir(dir)
	if err == nil {
		return root, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return dir, nil
}

// project reads the project's dependency project, returning nil
// when there is no project.
func readProject(dir string) (*deps.Project, error) {
	m, err := deps.ReadProject(os.DirFS(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return m, nil
}

// withReplacedVersions gives each replaced repository a placeholder version
// so the walk treats its import as pinned; the replace resolver serves it
// locally regardless.
func withReplacedVersions(
	versions map[string]string,
	replaceUnobin bool,
	replace map[deps.Dependency]string,
	replaceGoModules map[string]string,
) map[string]string {
	if !replaceUnobin && len(replace) == 0 && len(replaceGoModules) == 0 {
		return versions
	}
	if versions == nil {
		versions = map[string]string{}
	}
	if replaceUnobin {
		versions[toolchain.UnobinModulePath] = replacedVersion
	}
	for dep := range replace {
		if dep.Subdir == "" {
			versions[dep.URL] = replacedVersion
		} else {
			versions[dep.String()] = replacedVersion
		}
	}
	for modulePath := range replaceGoModules {
		versions[modulePath] = replacedVersion
	}
	return versions
}

// addProjectReplaces records a go.mod replace for every replaced
// repository that resolved to a Go library, pointing its module at the
// local path. UB libraries are compiled in, so they need no go.mod entry.
func addProjectReplaces(
	replaces codegen.Replaces, root string,
	replace map[deps.Dependency]string, goModules map[string]string,
) error {
	for modulePath := range goModules {
		path, suffix, ok := bestGoReplacement(replace, modulePath)
		if !ok {
			continue
		}
		abs, err := absReplacePath(root, path)
		if err != nil {
			return err
		}
		if suffix != "" && modulePathAtDir(abs) != modulePath {
			abs = filepath.Join(abs, filepath.FromSlash(suffix))
		}
		replaces[modulePath] = abs
	}
	return nil
}

func modulePathAtDir(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	return modfile.ModulePath(data)
}

func bestGoReplacement(
	replace map[deps.Dependency]string,
	importPath string,
) (string, string, bool) {
	bestPath := ""
	bestSuffix := ""
	bestLen := -1
	for dep, path := range replace {
		suffix, ok := replacementGoSuffix(dep, importPath)
		if !ok {
			continue
		}
		if n := goReplacementSpecificity(dep); n > bestLen {
			bestPath = path
			bestSuffix = suffix
			bestLen = n
		}
	}
	return bestPath, bestSuffix, bestLen >= 0
}

func replacementGoSuffix(dep deps.Dependency, importPath string) (string, bool) {
	base := replacementGoBase(dep)
	if importPath == base {
		return "", true
	}
	prefix := base + "/"
	if after, ok := strings.CutPrefix(importPath, prefix); ok {
		return after, true
	}
	return "", false
}

func replacementGoBase(dep deps.Dependency) string {
	if dep.Subdir == "" {
		return dep.URL
	}
	return dep.URL + "/" + dep.Subdir
}

func goReplacementSpecificity(dep deps.Dependency) int {
	return len(replacementGoBase(dep))
}

// absReplacePath resolves a replace target to an absolute path; a relative
// path is taken relative to root (the project root).
func absReplacePath(root, path string) (string, error) {
	return projectpkg.AbsReplacePath(root, path)
}

// pruneUnusedSpecs removes, per alias, the spec entries whose
// "<kind>.<type>" key the factory does not declare, and removes an alias
// left with no entries.
func pruneUnusedSpecs[T any](
	specs map[string]map[string][]T, used map[string]map[string]bool,
) {
	for alias, byType := range specs {
		if kept := program.KeepUsedTypes(byType, used[alias]); kept != nil {
			specs[alias] = kept
		} else {
			delete(specs, alias)
		}
	}
}

func schemaOnlyLibraryConfigSchemas(
	body syntax.FactoryBody,
	schemas map[string]ubruntime.LibraryConfigSchema,
) map[string]ubruntime.LibraryConfigSchema {
	if len(schemas) == 0 {
		return nil
	}
	imports := map[string]bool{}
	for _, imp := range body.Imports {
		if imp.Ref != nil {
			imports[imp.Ref.Value] = true
		}
	}
	out := map[string]ubruntime.LibraryConfigSchema{}
	for path, schema := range schemas {
		if !imports[path] {
			out[path] = schema
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func pruneUnusedSchemas(
	schemas map[string]*ubruntime.LibrarySchema,
	used map[string]map[string]bool,
) {
	for alias, schema := range schemas {
		if kept := program.KeepUsedSchema(schema, used[alias]); kept != nil {
			schemas[alias] = kept
		} else {
			delete(schemas, alias)
		}
	}
}

// ReadGoSchema reads a fetched Go library's source from sourcePath
// and returns its schema plus any warnings about registered types
// whose sibling Output struct could not be located. A missing path
// returns nil values with no error, which lets fake resolvers in
// tests fall through without having to write a real library to disk.
// Any other failure mode (missing Library() function, parse error,
// malformed source) is propagated so a broken import fails the
// compile. extra lists module roots beyond the library's own that
// the schema walker may read source from.
func ReadGoSchema(
	sourcePath string, extra ...goschema.ModuleRoot,
) (*ubruntime.LibrarySchema, []string, error) {
	return ReadGoSchemaWithCompatibility(sourcePath, nil, extra...)
}

// GoMajorMinor returns the running Go toolchain's `<major>.<minor>` so
// the generated go.mod's `go` directive matches the current toolchain.
func GoMajorMinor() string {
	return projectpkg.GoMajorMinor()
}

// DeriveStackName returns the stack name a source path implies: the
// lowercased basename of the file's directory.
func DeriveStackName(factoryPath string) string {
	return projectpkg.DeriveStackName(factoryPath)
}
