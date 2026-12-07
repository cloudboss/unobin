package e2etest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	cmdroot "github.com/cloudboss/unobin/cmd/unobin/root"
	cmdgenerate "github.com/cloudboss/unobin/cmd/unobin/root/generate"
	"github.com/cloudboss/unobin/internal/cmdconfig"
	"github.com/cloudboss/unobin/internal/cmdout"
	"github.com/cloudboss/unobin/pkg/gogen"
	"github.com/cloudboss/unobin/pkg/resolve"
)

func runSourceCase(t *testing.T, cfg config, executable string, c SourceCase) {
	t.Helper()
	if testing.Short() && c.Build {
		t.Skip("skipped: spawns go build")
	}
	workspace := copyCaseToWorkspace(t, c.Dir)
	logProgress(t, "%s: fixture copied", c.Name)
	if err := copySourceDirectories(workspace, cfg.sourceDirectories); err != nil {
		t.Fatal(err)
	}
	logProgress(t, "%s: source modules ready", c.Name)
	runRoot, cleanup, err := rootCommandRunner(workspace, c)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	expansions := map[string]string{
		"WORKSPACE": workspace,
		"REPO_ROOT": cfg.repoRoot,
	}
	for _, cmd := range c.Commands {
		cmd = cfg.command(sourceCommand(c, cmd))
		cmd = expandCommand(cmd, expansions)
		logProgress(t, "%s: command %s start: %s", c.Name, cmd.Name, strings.Join(cmd.Args, " "))
		got, err := runSourceCommand(t.Context(), workspace, executable, c, cmd, runRoot)
		if err != nil {
			t.Fatalf("%s: %v", cmd.Name, err)
		}
		logProgress(t, "%s: command %s done: exit %d", c.Name, cmd.Name, got.ExitCode)
		got, err = normalizeCaseCommandResult(got, cmd, cfg.repoRoot, workspace)
		if err != nil {
			t.Fatalf("%s: normalize output: %v", cmd.Name, err)
		}
		if err := compareCommandGoldens(c.Dir, cmd, got, updateEnabled()); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.Files) > 0 {
		logProgress(t, "%s: file checks start", c.Name)
		files, err := readFileResults(workspace, c.Files)
		if err != nil {
			t.Fatal(err)
		}
		files, err = normalizeCaseFileResults(files, c.Files, cfg.repoRoot, workspace)
		if err != nil {
			t.Fatal(err)
		}
		if err := compareFileGoldens(c.Dir, c.Files, files, updateEnabled()); err != nil {
			t.Fatal(err)
		}
		logProgress(t, "%s: file checks done", c.Name)
	}
	if err := checkFileExclusions(workspace, c.FileExclusions); err != nil {
		t.Fatal(err)
	}
	if err := checkAbsentFiles(workspace, c.AbsentFiles); err != nil {
		t.Fatal(err)
	}
}

func checkFileExclusions(
	workspace string,
	checks []FileExclusionCheck,
) error {
	for _, check := range checks {
		path := filepath.Join(workspace, filepath.FromSlash(check.Path))
		body, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", check.Path, err)
		}
		for _, excluded := range check.Text {
			excluded = expandValue(workspace, excluded)
			if bytes.Contains(body, []byte(excluded)) {
				return fmt.Errorf(
					"%s contains excluded text %q",
					check.Path,
					excluded,
				)
			}
		}
	}
	return nil
}

func sourceCasesNeedProcess(cases []SourceCase) bool {
	for _, c := range cases {
		if sourceExecutor(c) == "process" {
			return true
		}
	}
	return false
}

func sourceExecutor(c SourceCase) string {
	if c.Executor != "" {
		return c.Executor
	}
	return "process"
}

func sourceCommand(c SourceCase, cmd Command) Command {
	if cmd.Dir == "" {
		cmd.Dir = c.RootPath
	}
	return cmd
}

func runSourceCommand(
	ctx context.Context,
	workspace string,
	executable string,
	c SourceCase,
	cmd Command,
	runRoot rootCommandFunc,
) (CommandResult, error) {
	if sourceExecutor(c) == "root" {
		return runRoot(ctx, workspace, cmd)
	}
	return runCommand(ctx, workspace, executable, cmd)
}

type rootCommandFunc func(context.Context, string, Command) (CommandResult, error)

func checkAbsentFiles(workspace string, paths []string) error {
	for _, rel := range paths {
		path := filepath.Join(workspace, filepath.FromSlash(rel))
		_, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("stat %s: %w", rel, err)
		}
		return fmt.Errorf("%s exists", rel)
	}
	return nil
}

func copySourceDirectories(workspace string, directories map[string]string) error {
	for _, path := range slices.Sorted(maps.Keys(directories)) {
		target := filepath.Join(workspace, filepath.FromSlash(path))
		_, err := os.Stat(target)
		if err == nil {
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("stat source directory %s: %w", path, err)
		}
		if err := copyTree(directories[path], target); err != nil {
			return err
		}
	}
	return nil
}

func expandCommand(cmd Command, values map[string]string) Command {
	cmd.Args = expandWithValues(cmd.Args, values)
	cmd.Dir = expandStringWithValues(cmd.Dir, values)
	if len(cmd.Env) == 0 {
		return cmd
	}
	env := make(map[string]string, len(cmd.Env))
	for key, value := range cmd.Env {
		env[key] = expandStringWithValues(value, values)
	}
	cmd.Env = env
	return cmd
}

func expandWithValues(in []string, values map[string]string) []string {
	out := make([]string, 0, len(in))
	for _, value := range in {
		out = append(out, expandStringWithValues(value, values))
	}
	return out
}

func expandStringWithValues(value string, values map[string]string) string {
	return os.Expand(value, func(name string) string {
		if value, ok := values[name]; ok {
			return value
		}
		return "$" + name
	})
}

func rootCommandRunner(workspace string, c SourceCase) (rootCommandFunc, func(), error) {
	if sourceExecutor(c) != "root" {
		return nil, func() {}, nil
	}
	remotes, err := sourceRemoteMap(workspace, c.Remotes)
	if err != nil {
		return nil, nil, err
	}
	restoreResolver := cmdconfig.SetCompileResolverForTest(func(
		root string,
	) (resolve.Resolver, error) {
		return &sourceResolver{
			local:   resolve.NewLocalResolver(root),
			remotes: remotes,
		}, nil
	})
	restoreTags := cmdconfig.SetDepsListTagsForTest(func(url string) ([]string, error) {
		if tags, ok := c.Tags[url]; ok {
			return tags, nil
		}
		return nil, fmt.Errorf("fake tags: no tags for %s", url)
	})
	restoreRemoteResolver := cmdconfig.SetRemoteResolverForTest(func() (
		*resolve.RemoteResolver, error,
	) {
		return &resolve.RemoteResolver{
			CacheRoot: filepath.Join(workspace, "cache", "unobin"),
		}, nil
	})
	restoreGoLibraryAdapter := func() {}
	if c.GoLibrary != nil {
		source := *c.GoLibrary
		restoreGoLibraryAdapter = cmdgenerate.SetGoLibraryAdapterForTest(
			func(_, _ string) gogen.SchemaAdapter {
				return sourceGoLibraryAdapter{source: source}
			},
		)
	}
	cleanup := func() {
		restoreGoLibraryAdapter()
		restoreRemoteResolver()
		restoreTags()
		restoreResolver()
	}
	runRoot := func(ctx context.Context, workspace string, cmd Command) (CommandResult, error) {
		return runRootCommandWithVersion(ctx, workspace, cmd, c.CLIVersion)
	}
	return runRoot, cleanup, nil
}

type sourceGoLibraryAdapter struct {
	source GoLibrarySource
}

func (a sourceGoLibraryAdapter) Name() string {
	return a.source.Name
}

func (a sourceGoLibraryAdapter) FetchResources(
	context.Context,
	[]string,
) ([]gogen.ResourceSchema, error) {
	resources := make([]gogen.ResourceSchema, 0, len(a.source.Resources))
	for _, name := range a.source.Resources {
		resources = append(resources, gogen.ResourceSchema{
			GoName: name, CloudType: "test_" + strings.ToLower(name),
		})
	}
	return resources, nil
}

func (a sourceGoLibraryAdapter) FetchDataSources(
	context.Context,
	[]string,
) ([]gogen.DataSourceSchema, error) {
	dataSources := make([]gogen.DataSourceSchema, 0, len(a.source.DataSources))
	for _, name := range a.source.DataSources {
		dataSources = append(dataSources, gogen.DataSourceSchema{
			GoName: name, CloudType: "test_" + strings.ToLower(name),
		})
	}
	return dataSources, nil
}

func (a sourceGoLibraryAdapter) FetchConfiguration(
	context.Context,
) (*gogen.ConfigurationSchema, error) {
	if !a.source.Configuration {
		return nil, nil
	}
	return &gogen.ConfigurationSchema{
		GoName: "ProviderConfig",
		Fields: []gogen.Field{{Name: "Region", GoType: "string", Required: true}},
	}, nil
}

func runRootCommandWithVersion(
	ctx context.Context,
	workspace string,
	cmd Command,
	cliVersion string,
) (CommandResult, error) {
	if cliVersion == "" {
		return runRootCommand(ctx, workspace, cmd)
	}
	previous := cmdroot.Version
	cmdroot.Version = cliVersion
	defer func() { cmdroot.Version = previous }()
	return runRootCommand(ctx, workspace, cmd)
}

func sourceRemoteMap(workspace string, remotes []RemoteSource) (map[string]*resolve.Source, error) {
	out := make(map[string]*resolve.Source, len(remotes))
	for _, remote := range remotes {
		path := filepath.Join(workspace, filepath.FromSlash(remote.Path))
		source := &resolve.Source{
			Commit: remote.Commit,
			FS:     os.DirFS(path),
		}
		if remote.SourcePath {
			source.Path = path
		}
		if remote.ProjectPath != "" {
			projectPath := filepath.Join(workspace, filepath.FromSlash(remote.ProjectPath))
			source.ProjectFS = os.DirFS(projectPath)
			source.ProjectPath = projectPath
			source.ProjectSubdir = remote.ProjectSubdir
			source.PackageSubdir = remote.PackageSubdir
		}
		if remote.ModuleRootPath != "" {
			source.ModuleRootPath = filepath.Join(workspace, filepath.FromSlash(remote.ModuleRootPath))
		}
		source.ModulePath = remote.ModulePath
		source.GoImportPath = remote.GoImportPath
		out[remote.Key] = source
		if remote.Commit != "" {
			if at := strings.LastIndex(remote.Key, "@"); at >= 0 {
				out[remote.Key[:at+1]+remote.Commit] = source
			}
		}
	}
	return out, nil
}

type sourceResolver struct {
	local   *resolve.LocalResolver
	remotes map[string]*resolve.Source
}

func (r *sourceResolver) Resolve(ref resolve.ImportRef) (*resolve.Source, error) {
	if li, ok := ref.(*resolve.LocalImport); ok {
		return r.local.Resolve(li)
	}
	ri, ok := ref.(*resolve.RemoteImport)
	if !ok {
		return nil, fmt.Errorf("fake resolver: unsupported ref type %T", ref)
	}
	if src, found := r.remotes[sourceRemoteKey(ri.URL, ri.Subdir, ri.Version)]; found {
		return sourceWithFS(src), nil
	}
	if ri.Subdir != "" {
		prefix := ri.Subdir + "/"
		version, ok := strings.CutPrefix(ri.Version, prefix)
		if ok {
			key := sourceRemoteKey(ri.URL, ri.Subdir, version)
			if src, found := r.remotes[key]; found {
				return sourceWithFS(src), nil
			}
		}
	}
	return nil, fmt.Errorf(
		"fake resolver: no source for %s",
		sourceRemoteKey(ri.URL, ri.Subdir, ri.Version),
	)
}

func sourceWithFS(src *resolve.Source) *resolve.Source {
	if src == nil || src.FS != nil || src.Path == "" {
		return src
	}
	clone := *src
	clone.FS = os.DirFS(src.Path)
	return &clone
}

func sourceRemoteKey(url, subdir, version string) string {
	key := url + "@" + version
	if subdir != "" {
		key = url + "//" + subdir + "@" + version
	}
	return key
}

func runRootCommand(ctx context.Context, workspace string, cmd Command) (CommandResult, error) {
	dir, err := commandDir(workspace, cmd.Dir)
	if err != nil {
		return CommandResult{}, err
	}
	root := newSourceRootCommand()
	root.SetContext(ctx)
	root.SetArgs(cmd.Args)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	restoreDir, err := chdir(dir)
	if err != nil {
		return CommandResult{}, err
	}
	defer restoreDir()
	restoreEnv := setCommandEnv(cmd.Env)
	defer restoreEnv()
	err = root.Execute()
	cmdout.PrintUnreportedError(root, err)
	result := CommandResult{
		Stdout: stdout.String(),
		Stderr: stderr.String(),
	}
	if err != nil {
		result.ExitCode = 1
	}
	return result, nil
}

func newSourceRootCommand() *cobra.Command {
	resetSourceCommand(cmdroot.VersionCmd)
	resetSourceCommand(cmdroot.CheckCmd)
	resetSourceCommand(cmdroot.CompileCmd)
	resetSourceCommand(cmdroot.GenerateCmd)
	resetSourceCommand(cmdroot.FmtCmd)
	resetSourceCommand(cmdroot.PrintGraphCmd)
	resetSourceCommand(cmdroot.DepsCmd)
	resetSourceCommand(cmdroot.LSPCmd)
	root := &cobra.Command{
		Use:           "unobin",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(
		cmdroot.VersionCmd,
		cmdroot.CheckCmd,
		cmdroot.CompileCmd,
		cmdroot.GenerateCmd,
		cmdroot.FmtCmd,
		cmdroot.PrintGraphCmd,
		cmdroot.DepsCmd,
		cmdroot.LSPCmd,
	)
	return root
}

func resetSourceCommand(cmd *cobra.Command) {
	resetFlagSet(cmd.Flags())
	resetFlagSet(cmd.PersistentFlags())
	for _, child := range cmd.Commands() {
		resetSourceCommand(child)
	}
}

func resetFlagSet(flags *pflag.FlagSet) {
	flags.VisitAll(func(f *pflag.Flag) {
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			_ = sv.Replace(nil)
		} else {
			_ = f.Value.Set(f.DefValue)
		}
		f.Changed = false
	})
}

func chdir(dir string) (func(), error) {
	old, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if err := os.Chdir(dir); err != nil {
		return nil, err
	}
	return func() { _ = os.Chdir(old) }, nil
}

func setCommandEnv(env map[string]string) func() {
	previous := make(map[string]string, len(env))
	present := make(map[string]bool, len(env))
	for key, value := range env {
		old, ok := os.LookupEnv(key)
		previous[key] = old
		present[key] = ok
		_ = os.Setenv(key, value)
	}
	return func() {
		for key, value := range previous {
			if present[key] {
				_ = os.Setenv(key, value)
			} else {
				_ = os.Unsetenv(key)
			}
		}
	}
}

func buildUnobinCLI(ctx context.Context, repoRoot string, outDir string) (string, error) {
	binary := filepath.Join(outDir, "unobin")
	ldflags := "-X github.com/cloudboss/unobin/cmd/unobin/root.Version=v0.0.0"
	cmd := exec.CommandContext(
		ctx,
		"go",
		"build",
		"-buildvcs=false",
		"-ldflags",
		ldflags,
		"-o",
		binary,
		"./cmd/unobin",
	)
	cmd.Dir = repoRoot
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf(
			"build unobin CLI: %w\nstdout:\n%s\nstderr:\n%s",
			err,
			stdout.String(),
			stderr.String(),
		)
	}
	return binary, nil
}
