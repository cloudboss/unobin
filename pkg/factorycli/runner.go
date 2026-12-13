// Package factorycli is the CLI scaffolding every compiled factory binary
// links into. The generated `main.go` stays tiny: it embeds the
// factory-specific constants and calls Run with them.
package factorycli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/cloudboss/unobin/internal/cmdout"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/lang/syntax"
	"github.com/cloudboss/unobin/pkg/runtime"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

// EnvVarPrefix is the prefix unobin reads fallback input values from. An env
// var like `UB_INPUT_cluster_name=web-prod` sets the `cluster-name` input only
// when the stack file omits it, with snake case converted to kebab case.
const EnvVarPrefix = "UB_INPUT_"

// Info bundles everything a generated factory binary passes into Run.
// FactoryBody is the generated factory syntax body. LibraryPath is the
// binary's library-path identity (the same form Go libraries use); the
// operator's stack file asserts the same value under `factory.pin.library-path`.
// An empty LibraryPath disables that identity check.
type Info struct {
	FactoryName          string
	FactoryVersion       string
	ContentRevision      string
	FactoryBody          *syntax.FactoryBody
	LibraryPath          string
	Libraries            map[string]*runtime.Library
	LibraryConfigSchemas map[string]runtime.LibraryConfigSchema
	AssetBundle          []byte
	RootAssetSetID       string
	Registries           *Registries
	options              *rootOptions

	// UnobinVersion is the unobin version the factory was compiled
	// against, stamped at link time the way FactoryVersion is. Run
	// refuses to start when the binary links a different one; empty
	// (built outside the CLI) checks nothing.
	UnobinVersion string
}

// Run builds the cobra command tree and executes it. The process exits
// with status code 1 on error.
func Run(info Info) {
	root := newRootCmd(info)
	if err := root.Execute(); err != nil {
		printCommandError(root, err)
		os.Exit(1)
	}
}

func printCommandError(cmd *cobra.Command, err error) {
	if err == nil || cmdout.IsReported(err) {
		return
	}
	cmdout.PrintUnreportedError(cmd, err)
	if _, ok := errors.AsType[*runtime.ApplyError](err); ok {
		return
	}
	if pe, ok := errors.AsType[*runtime.PanicError](err); ok && len(pe.Stack) > 0 {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "\n%s\n", strings.TrimRight(string(pe.Stack), "\n"))
	}
}

func newRootCmd(info Info) *cobra.Command {
	registered, err := info.Registries.build()
	info.options = &rootOptions{registry: registered, registryError: err}
	root := &cobra.Command{
		Use:           info.FactoryName,
		Short:         "Compiled unobin factory " + info.FactoryName,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(
		&info.options.assetCacheDir,
		"asset-cache-dir",
		"",
		"Directory for materialized factory assets.",
	)
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		return checkRunnerStartup(cmd, info)
	}
	versionCmd := newVersionCmd(info)
	planCmd := newPlanCmd(info)
	applyCmd := newApplyCmd(info)
	validateCmd := newValidateCmd(info)
	schemaCmd, schemaShowCmd := newSchemaCmd(info)
	printGraphCmd := newPrintGraphCmd(info)
	root.AddCommand(versionCmd)
	root.AddCommand(planCmd)
	root.AddCommand(applyCmd)
	root.AddCommand(newRefreshCmd(info))
	root.AddCommand(validateCmd)
	root.AddCommand(newOutputCmd(info))
	root.AddCommand(schemaCmd)
	root.AddCommand(newStateCmd(info))
	root.AddCommand(printGraphCmd)
	root.AddCommand(newPinCmd(info))
	wrapTextStartupChecks(root, info, map[*cobra.Command]bool{
		versionCmd:    true,
		planCmd:       true,
		applyCmd:      true,
		validateCmd:   true,
		schemaCmd:     true,
		schemaShowCmd: true,
		printGraphCmd: true,
	})
	return root
}

func wrapTextStartupChecks(
	command *cobra.Command,
	info Info,
	skip map[*cobra.Command]bool,
) {
	for _, child := range command.Commands() {
		wrapTextStartupChecks(child, info, skip)
	}
	if skip[command] || command.Annotations[ownsStartupCheckAnnotation] == "true" {
		return
	}
	if command.RunE != nil {
		run := command.RunE
		command.RunE = func(cmd *cobra.Command, args []string) error {
			if err := writeLinkedUnobinText(cmd, info.UnobinVersion); err != nil {
				return err
			}
			return run(cmd, args)
		}
		return
	}
	if command.Run != nil {
		run := command.Run
		command.Run = nil
		command.RunE = func(cmd *cobra.Command, args []string) error {
			if err := writeLinkedUnobinText(cmd, info.UnobinVersion); err != nil {
				return err
			}
			run(cmd, args)
			return nil
		}
	}
}

func linkedUnobinDiagnostic(expected string) (diagnostic.Diagnostic, error) {
	notice, err := linkedUnobinStatus(expected)
	if err != nil || notice == "" {
		return diagnostic.Diagnostic{}, err
	}
	return diagnostic.Diagnostic{
		Code:     "unobin.factory.replaced-toolchain",
		Severity: diagnostic.SeverityInfo,
		Message:  notice,
	}, nil
}

func writeLinkedUnobinText(cmd *cobra.Command, expected string) error {
	return checkLinkedUnobin(cmd, expected, cmdout.FormatText, nil)
}

func checkLinkedUnobin(
	cmd *cobra.Command,
	expected string,
	format cmdout.Format,
	collector *diagnostic.Collector,
) error {
	d, err := linkedUnobinDiagnostic(expected)
	if err != nil {
		if format.Machine() {
			var collected []diagnostic.Diagnostic
			if collector != nil {
				collected = collector.Diagnostics()
			}
			return cmdout.WriteCommandError(cmd, format, collected, err)
		}
		return err
	}
	if d.Message == "" {
		return nil
	}
	if format.Machine() {
		diagnostic.Report(collector, d)
		return nil
	}
	return diagnostic.WriteText(cmd.ErrOrStderr(), d)
}

type factoryIdentity struct {
	Name            string  `json:"name"             ub:"name"`
	Version         string  `json:"version"          ub:"version"`
	ContentRevision string  `json:"content-revision" ub:"content-revision"`
	LibraryPath     *string `json:"library-path"     ub:"library-path"`
}

func factoryIdentityFor(info Info) factoryIdentity {
	var libraryPath *string
	if info.LibraryPath != "" {
		libraryPath = new(info.LibraryPath)
	}
	return factoryIdentity{
		Name:            info.FactoryName,
		Version:         info.FactoryVersion,
		ContentRevision: info.ContentRevision,
		LibraryPath:     libraryPath,
	}
}

type factoryVersionResult struct {
	Kind          string                  `json:"kind"           ub:"kind"`
	FormatVersion int                     `json:"format-version" ub:"format-version"`
	Factory       factoryIdentity         `json:"factory"        ub:"factory"`
	Diagnostics   []diagnostic.Diagnostic `json:"diagnostics"    ub:"diagnostics"`
}

type targetDescriptor struct {
	Path string `json:"path" ub:"path"`
	Type string `json:"type" ub:"type"`
}

func addStandardFormatFlag(command *cobra.Command) {
	command.Flags().String("format", "text", cmdout.FormatHelp())
}

func commandFormat(command *cobra.Command) (cmdout.Format, error) {
	value, err := command.Flags().GetString("format")
	if err != nil {
		return "", err
	}
	return cmdout.ParseFormat(value)
}

func commandResultFailure(
	command *cobra.Command,
	format cmdout.Format,
	diagnostics []diagnostic.Diagnostic,
	err error,
) error {
	if format.Machine() {
		return cmdout.WriteCommandError(command, format, diagnostics, err)
	}
	return err
}

const ownsStartupCheckAnnotation = "unobin.owns-startup-check"

func ownStartupCheck(command *cobra.Command) {
	if command.Annotations == nil {
		command.Annotations = map[string]string{}
	}
	command.Annotations[ownsStartupCheckAnnotation] = "true"
}

func beginCommandResult(
	command *cobra.Command,
	info Info,
) (cmdout.Format, *diagnostic.Collector, error) {
	format, err := commandFormat(command)
	if err != nil {
		return "", nil, err
	}
	collector := &diagnostic.Collector{}
	if err := checkLinkedUnobin(command, info.UnobinVersion, format, collector); err != nil {
		return "", nil, err
	}
	return format, collector, nil
}

func newVersionCmd(info Info) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print factory identity",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			formatValue, err := cmd.Flags().GetString("format")
			if err != nil {
				return err
			}
			format, err := cmdout.ParseFormat(formatValue)
			if err != nil {
				return err
			}
			collector := &diagnostic.Collector{}
			if err := checkLinkedUnobin(cmd, info.UnobinVersion, format, collector); err != nil {
				return err
			}
			if format == cmdout.FormatText {
				_, err := fmt.Fprintf(
					cmd.OutOrStdout(),
					"%s %s (content-revision %s)\n",
					info.FactoryName,
					info.FactoryVersion,
					info.ContentRevision,
				)
				return err
			}
			return cmdout.WriteDocument(cmd.OutOrStdout(), format, factoryVersionResult{
				Kind:          "factory-version",
				FormatVersion: 1,
				Factory:       factoryIdentityFor(info),
				Diagnostics:   collector.Diagnostics(),
			})
		},
	}
	cmd.Flags().String("format", "text", cmdout.FormatHelp())
	return cmd
}

func newApplyCmd(info Info) *cobra.Command {
	var (
		parallelism          int
		outputStr            string
		withUI               bool
		allowUnencryptedPlan bool
	)
	cmd := &cobra.Command{
		Use:   "apply <plan-file>",
		Short: "Run a previously computed plan",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runApplyCommand(
				cmd, info, args[0], parallelism, outputStr, withUI, allowUnencryptedPlan,
			)
		},
	}
	ownStartupCheck(cmd)
	addStandardFormatFlag(cmd)
	cmd.Flags().IntVar(&parallelism, "parallelism", 0,
		"Override the in-flight cap baked into the plan."+
			" Zero (the default) uses the value the plan was computed with.")
	cmd.Flags().StringVar(&outputStr, "output", "text",
		"Output format: text (human), json (NDJSON envelopes), unobin (one UB literal per line).")
	cmd.Flags().BoolVar(&withUI, "ui", false,
		"Serve a live view of the run and open it in a browser.")
	cmd.Flags().BoolVar(&allowUnencryptedPlan, "allow-unencrypted-plan", false,
		"Allow applying an unencrypted plan sealed with the noop encrypter.")
	return cmd
}

// uiLingerTimeout is how long apply keeps the run view up after the
// run ends when no browser has received the result yet, so a tab
// that is still opening can load the final state.
var uiLingerTimeout = 10 * time.Second

// teeApplyEvents forwards each event to the run view before passing
// it along to the renderer. The view never blocks, so the renderer
// stays the only consumer that can slow the stream down.
func teeApplyEvents(
	in <-chan runtime.ApplyEvent, out chan<- runtime.ApplyEvent, view applyRunView,
) {
	defer close(out)
	for ev := range in {
		view.Observe(ev)
		out <- ev
	}
}

// runViewMessage is the failure text the run view shows when an
// apply ends without a failed step, such as an interrupt or a state
// write problem. A step failure already reached the view as a fail
// event, so it needs no extra message.
func runViewMessage(err error) string {
	if err == nil {
		return ""
	}
	if _, ok := errors.AsType[*runtime.ApplyError](err); ok {
		return ""
	}
	return err.Error()
}

// writeApplyOutputs prints the final outputs in the requested
// format. Text emits `name: value` lines; json and unobin emit one
// apply-output envelope per name in alphabetical order. Names in
// sensitive get their value masked with the placeholder.
func writeApplyOutputs(
	out io.Writer, format Format, outputs map[string]any, sensitive map[string]bool,
) error {
	if format != FormatJSON && format != FormatUnobin {
		for _, k := range sortedMapKeys(outputs) {
			value := lang.RenderPretty(outputs[k])
			if sensitive[k] {
				value = sensitivePlaceholder
			}
			fmt.Fprintf(out, "%s: %s\n", k, value)
		}
		return nil
	}
	for _, k := range sortedMapKeys(outputs) {
		env := applyOutputEnv{
			Kind:  "apply-output",
			Name:  k,
			Value: outputs[k],
		}
		if sensitive[k] {
			env.Value = sensitivePlaceholder
		}
		if err := writeEnvelope(out, format, env); err != nil {
			return err
		}
	}
	return nil
}

type parsedFactory struct {
	syntaxBody *syntax.FactoryBody
	dag        *runtime.DAG
	libraries  map[string]*runtime.Library
}

func parseFactory(info Info) (*parsedFactory, error) {
	if info.FactoryBody == nil {
		return nil, errors.New("factory body is required")
	}
	dag := (*runtime.DAG)(nil)
	if info.options != nil && info.options.dag != nil {
		dag = info.options.dag
	} else {
		dag = runtime.BuildSyntaxDAG(*info.FactoryBody, info.Libraries)
	}
	return &parsedFactory{
		syntaxBody: info.FactoryBody,
		dag:        dag,
		libraries:  info.Libraries,
	}, nil
}

type resolvedState struct {
	config *stateConfig
	enc    sdkencrypt.Encrypter
	stack  string
	store  state.Backend
}

func loadStateRuntime(
	ctx context.Context,
	info Info,
	config *parsedStack,
	configPath string,
) (resolvedState, error) {
	if err := validateStateRefs(info, config, configPath); err != nil {
		return resolvedState{}, err
	}
	registered, err := info.registered()
	if err != nil {
		return resolvedState{}, err
	}
	sc, err := parseStateConfig(config, configPath)
	if err != nil {
		return resolvedState{}, err
	}
	enc, err := registered.resolveEncrypter(ctx, sc.Encrypter)
	if err != nil {
		return resolvedState{}, err
	}
	stack, err := stackName(configPath)
	if err != nil {
		return resolvedState{}, err
	}
	if err := state.ValidatePathSegment("stack", stack); err != nil {
		return resolvedState{}, err
	}
	store, err := registered.resolveBackend(ctx, sc.Backend, info.FactoryName, stack, enc)
	if err != nil {
		return resolvedState{}, err
	}
	return resolvedState{
		config: sc,
		enc:    enc,
		stack:  stack,
		store:  store,
	}, nil
}

// loadStore resolves a state backend from the state: block of a
// pre-parsed stack file. A stack file without a state: block is an error;
// a backend must be configured explicitly. stack is the per-stack
// directory name (the stack file basename for plan/refresh, or the
// plan file's embedded value for apply). configPath is preserved only
// for error messages.
func loadStore(
	ctx context.Context,
	info Info,
	config *parsedStack,
	configPath, stack string,
	enc sdkencrypt.Encrypter,
) (state.Backend, error) {
	if err := state.ValidatePathSegment("stack", stack); err != nil {
		return nil, err
	}
	registered, err := info.registered()
	if err != nil {
		return nil, err
	}
	sc, err := parseStateConfig(config, configPath)
	if err != nil {
		return nil, err
	}
	return registered.resolveBackend(ctx, sc.Backend, info.FactoryName, stack, enc)
}

// stackName derives a stack name from the stack file path. The
// basename minus any extension is the id, so `prod.ub` becomes "prod"
// and `staging.ub` becomes "staging". A missing stack file path falls
// back to "default" to keep the tests and dev workflows that pass none.
func stackName(configPath string) (string, error) {
	if configPath == "" {
		return "default", nil
	}
	base := filepath.Base(configPath)
	if base == "." || base == ".." || base == string(filepath.Separator) || base == ".ub" {
		return "", fmt.Errorf("invalid stack config path %q", configPath)
	}
	name := base
	if i := strings.LastIndex(base, "."); i > 0 {
		name = base[:i]
	}
	if err := state.ValidatePathSegment("stack", name); err != nil {
		return "", fmt.Errorf("invalid stack config path %q: %w", configPath, err)
	}
	return name, nil
}

// loadEncrypter resolves the encrypter from the `encryption:` block of
// a pre-parsed stack file. With a nil file, or no encryption block
// present, the resolver falls back to the env-key encrypter against
// `UB_STATE_KEY`, or the no-op pass-through if that env var is unset.
// configPath is preserved only for error messages.
func loadEncrypter(
	ctx context.Context, info Info, config *parsedStack, configPath string,
) (sdkencrypt.Encrypter, error) {
	if err := validateStateRefs(info, config, configPath); err != nil {
		return nil, err
	}
	registered, err := info.registered()
	if err != nil {
		return nil, err
	}
	sc, err := parseStateConfig(config, configPath)
	if err != nil {
		return nil, err
	}
	return registered.resolveEncrypter(ctx, sc.Encrypter)
}

func commandBaseContext(cmd *cobra.Command) context.Context {
	if cmd != nil && cmd.Context() != nil {
		return cmd.Context()
	}
	return context.Background()
}

func commandSignalContext(cmd *cobra.Command) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(commandBaseContext(cmd), os.Interrupt, syscall.SIGTERM)
}
