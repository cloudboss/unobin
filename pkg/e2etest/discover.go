package e2etest

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cloudboss/unobin/pkg/program"
)

// Option configures e2e case execution.
type Option func(*config)

type config struct {
	repoRoot          string
	unobinExecutable  string
	buildProfile      program.BuildProfile
	goModules         map[string]string
	sourceDirectories map[string]string
	env               map[string]string
}

// CompiledCase describes a compiled-factory e2e case.
type CompiledCase struct {
	Name                string               `json:"name"`
	Dir                 string               `json:"-"`
	FactoryPath         string               `json:"factoryPath"`
	LibraryPath         string               `json:"libraryPath"`
	BuildProfile        program.BuildProfile `json:"buildProfile,omitempty"`
	Build               bool                 `json:"build"`
	EmptyDirectories    []string             `json:"emptyDirectories"`
	RemoveAfterCompile  []string             `json:"removeAfterCompile"`
	AssetBundle         *AssetBundleCheck    `json:"assetBundle"`
	AssetCache          *AssetCacheCheck     `json:"assetCache"`
	AssetIdentity       *AssetIdentityCheck  `json:"assetIdentity"`
	Commands            []Command            `json:"commands"`
	Files               []FileCheck          `json:"files"`
	FileExclusions      []FileExclusionCheck `json:"fileExclusions"`
	PlanSummaries       []PlanSummaryCheck   `json:"planSummaries"`
	PlanEnvelopes       []PlanEnvelopeCheck  `json:"planEnvelopes"`
	StateEnvelopes      []StateEnvelopeCheck `json:"stateEnvelopes"`
	AbsentFiles         []string             `json:"absentFiles"`
	StateSummary        string               `json:"stateSummary"`
	StateSeed           string               `json:"stateSeed"`
	ExtraStateSnapshots int                  `json:"extraStateSnapshots"`
	StateLocks          []string             `json:"stateLocks"`
	Deterministic       bool                 `json:"deterministic"`
}

// SourceCase describes a source-root CLI e2e case.
type SourceCase struct {
	Name           string               `json:"name"`
	Dir            string               `json:"-"`
	RootPath       string               `json:"rootPath"`
	Executor       string               `json:"executor"`
	CLIVersion     string               `json:"cliVersion"`
	Build          bool                 `json:"build"`
	Remotes        []RemoteSource       `json:"remotes"`
	Tags           map[string][]string  `json:"tags"`
	GoLibrary      *GoLibrarySource     `json:"goLibrary"`
	Commands       []Command            `json:"commands"`
	Files          []FileCheck          `json:"files"`
	FileExclusions []FileExclusionCheck `json:"fileExclusions"`
	AbsentFiles    []string             `json:"absentFiles"`
}

type GoLibrarySource struct {
	Name          string   `json:"name"`
	Resources     []string `json:"resources"`
	DataSources   []string `json:"dataSources"`
	Configuration bool     `json:"configuration"`
}

// RemoteSource describes a fake remote repository used by source-root cases.
type RemoteSource struct {
	Key            string `json:"key"`
	Path           string `json:"path"`
	Commit         string `json:"commit"`
	ProjectPath    string `json:"projectPath"`
	ProjectSubdir  string `json:"projectSubdir"`
	PackageSubdir  string `json:"packageSubdir"`
	SourcePath     bool   `json:"sourcePath"`
	ModuleRootPath string `json:"moduleRootPath"`
	ModulePath     string `json:"modulePath"`
	GoImportPath   string `json:"goImportPath"`
}

// Command describes one subprocess invocation.
type Command struct {
	Name            string            `json:"name"`
	Args            []string          `json:"args"`
	Dir             string            `json:"dir"`
	Env             map[string]string `json:"env"`
	Stdout          string            `json:"stdout"`
	Stderr          string            `json:"stderr"`
	Normalize       string            `json:"normalize"`
	ExitCode        int               `json:"exitCode"`
	SkipPin         bool              `json:"skipPin"`
	TamperPlanFiles []string          `json:"tamperPlanFiles"`
	WaitFiles       []string          `json:"waitFiles"`
}

// FileCheck describes a file compared to a golden.
type FileCheck struct {
	Path      string `json:"path"`
	Want      string `json:"want"`
	Normalize string `json:"normalize,omitempty"`
}

// FileExclusionCheck rejects text in a generated text or binary file.
type FileExclusionCheck struct {
	Path string   `json:"path"`
	Text []string `json:"text"`
}

type AssetBundleCheck struct {
	SetCount  int `json:"setCount"`
	BlobCount int `json:"blobCount"`
}

type AssetCacheCheck struct {
	Path           string `json:"path"`
	ReferenceCount int    `json:"referenceCount"`
}

type AssetIdentityCheck struct {
	Asset           string `json:"asset"`
	StableEntry     string `json:"stableEntry"`
	ChangePath      string `json:"changePath"`
	ReplacementPath string `json:"replacementPath"`
}

// PlanSummaryCheck describes a plan file decoded and compared to a golden.
type PlanSummaryCheck struct {
	Path          string `json:"path"`
	Want          string `json:"want"`
	IncludeInputs bool   `json:"includeInputs"`
	Full          bool   `json:"full,omitempty"`
}

// PlanEnvelopeCheck describes a plan envelope compared to a golden.
type PlanEnvelopeCheck struct {
	Path string `json:"path"`
	Want string `json:"want"`
}

// StateEnvelopeCheck describes a current state envelope compared to a golden.
type StateEnvelopeCheck struct {
	Stack string `json:"stack"`
	Want  string `json:"want"`
}

// RunCompiledCases runs compiled-factory cases found under dir.
func RunCompiledCases(t *testing.T, dir string, opts ...Option) {
	t.Helper()
	cases, err := DiscoverCompiledCases(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := newConfig(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			runCompiledCase(t, cfg, c)
		})
	}
}

// RunSourceCases runs source-root cases found under dir.
func RunSourceCases(t *testing.T, dir string, opts ...Option) {
	t.Helper()
	cases, err := DiscoverSourceCases(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := newConfig(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	executable := cfg.unobinExecutable
	if executable == "" && sourceCasesNeedProcess(cases) {
		if testing.Short() {
			t.Skip("skipped: builds unobin CLI")
		}
		logProgress(t, "source cases: unobin CLI build start")
		executable, err = buildUnobinCLI(t.Context(), cfg.repoRoot, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		logProgress(t, "source cases: unobin CLI build done")
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			runSourceCase(t, cfg, executable, c)
		})
	}
}

// DiscoverCompiledCases reads compiled-factory case.json files under dir.
func DiscoverCompiledCases(dir string) ([]CompiledCase, error) {
	caseDirs, err := discoverCaseDirs(dir)
	if err != nil {
		return nil, err
	}
	cases := make([]CompiledCase, 0, len(caseDirs))
	for _, caseDir := range caseDirs {
		var c CompiledCase
		if err := decodeCase(caseDir, &c); err != nil {
			return nil, err
		}
		c.Dir = caseDir
		if err := validateCompiledCase(c); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(caseDir, "case.json"), err)
		}
		cases = append(cases, c)
	}
	slices.SortFunc(cases, func(a, b CompiledCase) int {
		return cmp.Compare(a.Name, b.Name)
	})
	if err := rejectDuplicateNames(compiledNames(cases)); err != nil {
		return nil, err
	}
	return cases, nil
}

// DiscoverSourceCases reads source-root case.json files under dir.
func DiscoverSourceCases(dir string) ([]SourceCase, error) {
	caseDirs, err := discoverCaseDirs(dir)
	if err != nil {
		return nil, err
	}
	cases := make([]SourceCase, 0, len(caseDirs))
	for _, caseDir := range caseDirs {
		var c SourceCase
		if err := decodeCase(caseDir, &c); err != nil {
			return nil, err
		}
		c.Dir = caseDir
		if err := validateSourceCase(c); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(caseDir, "case.json"), err)
		}
		cases = append(cases, c)
	}
	slices.SortFunc(cases, func(a, b SourceCase) int {
		return cmp.Compare(a.Name, b.Name)
	})
	if err := rejectDuplicateNames(sourceNames(cases)); err != nil {
		return nil, err
	}
	return cases, nil
}

func discoverCaseDirs(dir string) ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "case.json" {
			return nil
		}
		dirs = append(dirs, filepath.Dir(path))
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("no cases under %s", dir)
	}
	slices.Sort(dirs)
	return dirs, nil
}

func decodeCase(caseDir string, v any) error {
	path := filepath.Join(caseDir, "case.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

func validateCompiledCase(c CompiledCase) error {
	if c.Name == "" {
		return fmt.Errorf("name is required")
	}
	if err := checkRelPath("factoryPath", c.FactoryPath); err != nil {
		return err
	}
	if c.BuildProfile != "" {
		if _, err := program.ParseBuildProfile(string(c.BuildProfile)); err != nil {
			return err
		}
	}
	if err := validateRequiredPaths("emptyDirectories", c.EmptyDirectories); err != nil {
		return err
	}
	if err := validateRequiredPaths("removeAfterCompile", c.RemoveAfterCompile); err != nil {
		return err
	}
	if err := validateAssetBundleCheck(c.AssetBundle); err != nil {
		return err
	}
	if err := validateAssetCacheCheck(c.AssetCache); err != nil {
		return err
	}
	if err := validateAssetIdentityCheck(c.AssetIdentity); err != nil {
		return err
	}
	if err := validateCommands(c.Commands); err != nil {
		return err
	}
	if err := validateFiles(c.Files); err != nil {
		return err
	}
	if err := validateFileExclusions(c.FileExclusions); err != nil {
		return err
	}
	if err := validatePlanSummaries(c.PlanSummaries); err != nil {
		return err
	}
	if err := validatePlanEnvelopes(c.PlanEnvelopes); err != nil {
		return err
	}
	if err := validateStateEnvelopes(c.StateEnvelopes); err != nil {
		return err
	}
	if err := validateAbsentFiles(c.AbsentFiles); err != nil {
		return err
	}
	if err := checkRelPath("stateSummary", c.StateSummary); err != nil {
		return err
	}
	if err := checkRelPath("stateSeed", c.StateSeed); err != nil {
		return err
	}
	return validateStateLocks(c.StateLocks)
}

func validateStateLocks(stacks []string) error {
	for i, stack := range stacks {
		if err := checkRelPath(fmt.Sprintf("stateLocks[%d]", i), stack); err != nil {
			return err
		}
	}
	return nil
}

func validateSourceCase(c SourceCase) error {
	if c.Name == "" {
		return fmt.Errorf("name is required")
	}
	if c.Executor != "" && c.Executor != "process" && c.Executor != "root" {
		return fmt.Errorf("executor must be process or root")
	}
	if err := checkRelPath("rootPath", c.RootPath); err != nil {
		return err
	}
	if err := validateRemotes(c.Remotes); err != nil {
		return err
	}
	if err := validateCommands(c.Commands); err != nil {
		return err
	}
	if err := validateFiles(c.Files); err != nil {
		return err
	}
	if err := validateFileExclusions(c.FileExclusions); err != nil {
		return err
	}
	return validateAbsentFiles(c.AbsentFiles)
}

func validatePlanSummaries(checks []PlanSummaryCheck) error {
	for i, check := range checks {
		prefix := fmt.Sprintf("planSummaries[%d]", i)
		if err := checkRelPath(prefix+".path", check.Path); err != nil {
			return err
		}
		if err := checkRelPath(prefix+".want", check.Want); err != nil {
			return err
		}
	}
	return nil
}

func validatePlanEnvelopes(checks []PlanEnvelopeCheck) error {
	for i, check := range checks {
		prefix := fmt.Sprintf("planEnvelopes[%d]", i)
		if err := checkRelPath(prefix+".path", check.Path); err != nil {
			return err
		}
		if err := checkRelPath(prefix+".want", check.Want); err != nil {
			return err
		}
	}
	return nil
}

func validateStateEnvelopes(checks []StateEnvelopeCheck) error {
	for i, check := range checks {
		prefix := fmt.Sprintf("stateEnvelopes[%d]", i)
		if err := checkRelPath(prefix+".stack", check.Stack); err != nil {
			return err
		}
		if err := checkRelPath(prefix+".want", check.Want); err != nil {
			return err
		}
	}
	return nil
}

func validateAbsentFiles(paths []string) error {
	for i, path := range paths {
		if err := checkRelPath(fmt.Sprintf("absentFiles[%d]", i), path); err != nil {
			return err
		}
	}
	return nil
}

func validateRemotes(remotes []RemoteSource) error {
	for i, remote := range remotes {
		prefix := fmt.Sprintf("remotes[%d]", i)
		if remote.Key == "" {
			return fmt.Errorf("%s.key is required", prefix)
		}
		if err := checkRelPath(prefix+".path", remote.Path); err != nil {
			return err
		}
		if err := checkRelPath(prefix+".projectPath", remote.ProjectPath); err != nil {
			return err
		}
		if remote.ProjectPath == "" && (remote.ProjectSubdir != "" || remote.PackageSubdir != "") {
			return fmt.Errorf("%s.projectPath is required with project metadata", prefix)
		}
		if err := checkRelPath(prefix+".moduleRootPath", remote.ModuleRootPath); err != nil {
			return err
		}
	}
	return nil
}

func validateCommands(commands []Command) error {
	for i, cmd := range commands {
		prefix := fmt.Sprintf("commands[%d]", i)
		if cmd.Name == "" {
			return fmt.Errorf("%s.name is required", prefix)
		}
		if err := checkRelPath(prefix+".dir", cmd.Dir); err != nil {
			return err
		}
		if err := checkRelPath(prefix+".stdout", cmd.Stdout); err != nil {
			return err
		}
		if err := checkRelPath(prefix+".stderr", cmd.Stderr); err != nil {
			return err
		}
		if cmd.Normalize != "" && cmd.Normalize != "json" {
			return fmt.Errorf("%s.normalize: unknown value %q (want json)", prefix, cmd.Normalize)
		}
		for j, path := range cmd.TamperPlanFiles {
			field := fmt.Sprintf("%s.tamperPlanFiles[%d]", prefix, j)
			if err := checkRelPath(field, path); err != nil {
				return err
			}
		}
		for j, path := range cmd.WaitFiles {
			if err := checkRelPath(fmt.Sprintf("%s.waitFiles[%d]", prefix, j), path); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateFiles(files []FileCheck) error {
	for i, file := range files {
		prefix := fmt.Sprintf("files[%d]", i)
		if file.Normalize != "" && file.Normalize != "state-snapshot" {
			return fmt.Errorf("%s.normalize: unknown value %q", prefix, file.Normalize)
		}
		if err := checkRelPath(prefix+".path", file.Path); err != nil {
			return err
		}
		if err := checkRelPath(prefix+".want", file.Want); err != nil {
			return err
		}
	}
	return nil
}

func validateFileExclusions(checks []FileExclusionCheck) error {
	for i, check := range checks {
		prefix := fmt.Sprintf("fileExclusions[%d]", i)
		if err := checkRelPath(prefix+".path", check.Path); err != nil {
			return err
		}
		if check.Path == "" {
			return fmt.Errorf("%s.path is required", prefix)
		}
		for j, text := range check.Text {
			if text == "" {
				return fmt.Errorf("%s.text[%d] is required", prefix, j)
			}
		}
	}
	return nil
}

func validateRequiredPaths(field string, paths []string) error {
	for i, path := range paths {
		name := fmt.Sprintf("%s[%d]", field, i)
		if path == "" {
			return fmt.Errorf("%s is required", name)
		}
		if err := checkRelPath(name, path); err != nil {
			return err
		}
		if filepath.Clean(filepath.FromSlash(path)) == "." {
			return fmt.Errorf("%s must name a path under the case directory", name)
		}
	}
	return nil
}

func validateAssetBundleCheck(check *AssetBundleCheck) error {
	if check == nil {
		return nil
	}
	if check.SetCount <= 0 {
		return fmt.Errorf("assetBundle.setCount must be positive")
	}
	if check.BlobCount <= 0 {
		return fmt.Errorf("assetBundle.blobCount must be positive")
	}
	return nil
}

func validateAssetCacheCheck(check *AssetCacheCheck) error {
	if check == nil {
		return nil
	}
	if check.Path == "" {
		return fmt.Errorf("assetCache.path is required")
	}
	if err := checkRelPath("assetCache.path", check.Path); err != nil {
		return err
	}
	if check.ReferenceCount <= 0 {
		return fmt.Errorf("assetCache.referenceCount must be positive")
	}
	return nil
}

func validateAssetIdentityCheck(check *AssetIdentityCheck) error {
	if check == nil {
		return nil
	}
	if check.Asset == "" {
		return fmt.Errorf("assetIdentity.asset is required")
	}
	fields := []struct {
		name  string
		value string
	}{
		{name: "stableEntry", value: check.StableEntry},
		{name: "changePath", value: check.ChangePath},
		{name: "replacementPath", value: check.ReplacementPath},
	}
	for _, field := range fields {
		name := "assetIdentity." + field.name
		if field.value == "" {
			return fmt.Errorf("%s is required", name)
		}
		if err := checkRelPath(name, field.value); err != nil {
			return err
		}
	}
	return nil
}

func checkRelPath(field, path string) error {
	if path == "" {
		return nil
	}
	if filepath.IsAbs(path) {
		return fmt.Errorf("%s must be relative", field)
	}
	clean := filepath.Clean(filepath.FromSlash(path))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s must stay under the case directory", field)
	}
	return nil
}

func rejectDuplicateNames(names []string) error {
	for i := 1; i < len(names); i++ {
		if names[i] == names[i-1] {
			return fmt.Errorf("duplicate case name %s", names[i])
		}
	}
	return nil
}

func compiledNames(cases []CompiledCase) []string {
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		names = append(names, c.Name)
	}
	return names
}

func sourceNames(cases []SourceCase) []string {
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		names = append(names, c.Name)
	}
	return names
}
