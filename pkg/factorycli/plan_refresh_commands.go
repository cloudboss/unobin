package factorycli

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/cloudboss/unobin/internal/cmdout"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/filechange"
	"github.com/cloudboss/unobin/pkg/graphprint"
	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/runtime"
	sdkencrypt "github.com/cloudboss/unobin/pkg/sdk/encrypt"
	"github.com/cloudboss/unobin/pkg/sdk/state"
)

func newPlanCmd(info Info) *cobra.Command {
	var (
		configPath           string
		outPath              string
		allowVersionMismatch bool
		parallelism          int
		destroy              bool
		ascii                bool
		full                 bool
	)
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Show what apply would do",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			format, err := commandFormat(cmd)
			if err != nil {
				return err
			}
			collector := &diagnostic.Collector{}
			if err := checkLinkedUnobin(cmd, info.UnobinVersion, format, collector); err != nil {
				return err
			}
			config, err := parseStackFile(configPath)
			if err != nil {
				return commandResultFailure(cmd, format, collector.Diagnostics(), err)
			}
			if err := verifyFactoryEnvelope(info, config, configPath, allowVersionMismatch); err != nil {
				return commandResultFailure(cmd, format, collector.Diagnostics(), err)
			}
			return doPlanWithOptions(
				cmd, info, config, configPath, outPath, parallelism, destroy,
				planRenderOptions{ascii: ascii, full: full},
				format, collector.Diagnostics(),
			)
		},
	}
	addStandardFormatFlag(cmd)
	cmd.Flags().StringVarP(&configPath, "config", "c", "",
		"Path to a stack file for inputs and state settings.")
	cmd.Flags().StringVarP(&outPath, "out", "o", "",
		"Write the plan to this file so apply can consume it.")
	cmd.Flags().BoolVar(&allowVersionMismatch, "allow-version-mismatch", false,
		"Run even when the stack file does not pin this binary's version.")
	cmd.Flags().IntVar(&parallelism, "parallelism", 0,
		"Override the in-flight cap baked into the plan."+
			" Zero (the default) falls back to the stack file, then to the runtime default.")
	cmd.Flags().BoolVar(&destroy, "destroy", false,
		"Plan to destroy every resource in state instead of converging on the source.")
	cmd.Flags().BoolVar(&ascii, "ascii", false,
		"Render the plan with plain ASCII symbols instead of the default arrows.")
	cmd.Flags().BoolVar(&full, "full", false,
		"Print complete plan values without truncating long fields.")
	return cmd
}

func doPlan(
	cmd *cobra.Command, info Info, config *parsedStack,
	configPath, outPath string, parallelismOverride int, destroy, ascii bool,
) error {
	return doPlanWithFormat(
		cmd, info, config, configPath, outPath, parallelismOverride, destroy, ascii,
		cmdout.FormatText, nil,
	)
}

func doPlanWithFormat(
	cmd *cobra.Command, info Info, config *parsedStack,
	configPath, outPath string, parallelismOverride int, destroy, ascii bool,
	format cmdout.Format, diagnostics []diagnostic.Diagnostic,
) error {
	return doPlanWithOptions(
		cmd, info, config, configPath, outPath, parallelismOverride, destroy,
		planRenderOptions{ascii: ascii},
		format, diagnostics,
	)
}

func doPlanWithOptions(
	cmd *cobra.Command, info Info, config *parsedStack,
	configPath, outPath string, parallelismOverride int, destroy bool,
	renderOpts planRenderOptions,
	format cmdout.Format, diagnostics []diagnostic.Diagnostic,
) error {
	fail := func(err error) error {
		return commandResultFailure(cmd, format, diagnostics, err)
	}
	parsed, err := parseFactory(info)
	if err != nil {
		return fail(err)
	}
	assets, err := runnerAssetsFor(info)
	if err != nil {
		return fail(err)
	}
	dag := parsed.dag
	inputs, err := buildInputs(
		config,
		configPath,
		parsed,
		info.Libraries,
		info.LibraryConfigSchemas,
	)
	if err != nil {
		return fail(err)
	}
	ctx, stop := commandSignalContext(cmd)
	defer stop()
	stateRT, err := loadStateRuntime(ctx, info, config, configPath)
	if err != nil {
		return fail(err)
	}
	enc := stateRT.enc
	store := stateRT.store
	if parallelismOverride < 0 {
		return fail(fmt.Errorf("--parallelism must be positive, got %d", parallelismOverride))
	}
	parallelism, err := loadParallelism(config, configPath)
	if err != nil {
		return fail(err)
	}
	if parallelismOverride > 0 {
		parallelism = parallelismOverride
	}
	exec := &runtime.Executor{
		SyntaxSource: parsed.syntaxBody,
		DAG:          dag,
		Libraries:    info.Libraries,
		Inputs:       inputs,
		Store:        store,
		Factory: state.FactoryInfo{
			Name:            info.FactoryName,
			Version:         info.FactoryVersion,
			ContentRevision: info.ContentRevision,
		},
		Parallelism: parallelism,
		Destroy:     destroy,
	}
	assets.configureExecutor(exec)
	stopProgress := func() {}
	if format == cmdout.FormatText {
		exec.PlanEvents, stopProgress = startPlanProgress(
			cmd.ErrOrStderr(), "Planning", true,
		)
		defer stopProgress()
	}
	plan, err := exec.Plan(ctx)
	stopProgress()
	if err != nil {
		return fail(err)
	}
	plan.Backend = toRuntimeStateRef(stateRT.config.Backend)
	if format == cmdout.FormatText {
		printPlanWithOptions(cmd.OutOrStdout(), plan, renderOpts)
		_, _, err := writePlanArtifact(ctx, outPath, plan, enc)
		return err
	}
	digest, file, err := writePlanArtifact(ctx, outPath, plan, enc)
	if err != nil {
		if file != nil {
			err = cmdout.WithFiles(err, []filechange.Change{*file})
		}
		return fail(err)
	}
	result, err := buildPlanSummary(info, plan, digest, file, diagnostics)
	if err != nil {
		return fail(err)
	}
	return cmdout.WriteDocument(cmd.OutOrStdout(), format, result)
}

func writePlanArtifact(
	ctx context.Context,
	path string,
	plan *runtime.Plan,
	enc sdkencrypt.Encrypter,
) (*string, *filechange.Change, error) {
	if path == "" {
		return nil, nil, nil
	}
	sealed, err := runtime.SealPlan(ctx, plan, enc)
	if err != nil {
		return nil, nil, err
	}
	digestBytes := sha256.Sum256(sealed)
	digest := fmt.Sprintf("sha256:%x", digestBytes)
	change, err := filechange.WriteFile(path, sealed, 0o600)
	if err != nil {
		if change.Action == "" {
			return nil, nil, err
		}
		return nil, &change, err
	}
	return &digest, &change, nil
}

func newRefreshCmd(info Info) *cobra.Command {
	var (
		configPath           string
		allowVersionMismatch bool
	)
	cmd := &cobra.Command{
		Use:   "refresh",
		Short: "Update state to match what each resource currently reports",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			format, collector, err := beginCommandResult(cmd, info)
			if err != nil {
				return err
			}
			config, err := parseStackFile(configPath)
			if err != nil {
				return commandResultFailure(cmd, format, collector.Diagnostics(), err)
			}
			if err := verifyFactoryEnvelope(info, config, configPath, allowVersionMismatch); err != nil {
				return commandResultFailure(cmd, format, collector.Diagnostics(), err)
			}
			return doRefreshWithFormat(
				cmd, info, config, configPath, format, collector.Diagnostics(),
			)
		},
	}
	ownStartupCheck(cmd)
	addStandardFormatFlag(cmd)
	cmd.Flags().StringVarP(&configPath, "config", "c", "",
		"Path to a stack file for inputs and state settings.")
	cmd.Flags().BoolVar(&allowVersionMismatch, "allow-version-mismatch", false,
		"Run even when the stack file does not pin this binary's version.")
	return cmd
}

func doRefreshWithFormat(
	cmd *cobra.Command,
	info Info,
	config *parsedStack,
	configPath string,
	format cmdout.Format,
	diagnostics []diagnostic.Diagnostic,
) error {
	fail := func(err error) error {
		return commandResultFailure(cmd, format, diagnostics, err)
	}
	parsed, err := parseFactory(info)
	if err != nil {
		return fail(err)
	}
	assets, err := runnerAssetsFor(info)
	if err != nil {
		return fail(err)
	}
	dag := parsed.dag
	inputs, err := buildInputs(
		config,
		configPath,
		parsed,
		info.Libraries,
		info.LibraryConfigSchemas,
	)
	if err != nil {
		return fail(err)
	}
	ctx, stop := commandSignalContext(cmd)
	defer stop()
	stateRT, err := loadStateRuntime(ctx, info, config, configPath)
	if err != nil {
		return fail(err)
	}
	stack := stateRT.stack
	store := stateRT.store
	exec := &runtime.Executor{
		SyntaxSource: parsed.syntaxBody,
		DAG:          dag,
		Libraries:    info.Libraries,
		Inputs:       inputs,
		Store:        store,
		Factory: state.FactoryInfo{
			Name:            info.FactoryName,
			Version:         info.FactoryVersion,
			ContentRevision: info.ContentRevision,
		},
	}
	assets.configureExecutor(exec)
	stopProgress := func() {}
	if format == cmdout.FormatText {
		exec.PlanEvents, stopProgress = startPlanProgress(
			cmd.ErrOrStderr(), "Refreshing", false,
		)
		defer stopProgress()
	}
	res, err := exec.Refresh(ctx)
	stopProgress()
	if format == cmdout.FormatText {
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Refreshed %d, removed %d.\n", res.Refreshed, res.Dropped)
		if res.WrittenRev != "" {
			fmt.Fprintf(out, "State rev: %s\n", res.WrittenRev)
		}
		return nil
	}
	if err != nil && (res == nil || res.WrittenRev == "") {
		return stateCommandFailure(cmd, format, diagnostics, err)
	}
	if res == nil {
		return stateCommandFailure(cmd, format, diagnostics, err)
	}
	var revision *string
	if res.WrittenRev != "" {
		revision = new(res.WrittenRev)
	}
	resultDiagnostics := diagnostics
	if err != nil {
		resultDiagnostics = diagnostic.Merge(diagnostics, stateErrorDiagnostics(err))
	}
	document := buildRefreshResult(
		info, stack, err == nil, res.Refreshed, res.Dropped, revision, resultDiagnostics,
	)
	if writeErr := cmdout.WriteDocument(cmd.OutOrStdout(), format, document); writeErr != nil {
		return writeErr
	}
	if err != nil {
		return cmdout.Reported(err)
	}
	return nil
}

func newPrintGraphCmd(info Info) *cobra.Command {
	var formatValue string
	cmd := &cobra.Command{
		Use:   "print-graph",
		Short: "Print the factory's dependency graph",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			format, err := graphprint.ParseFormat(formatValue)
			if err != nil {
				return err
			}
			collector := &diagnostic.Collector{}
			startupFormat := cmdout.FormatText
			if format.Machine() {
				startupFormat = cmdout.Format(format)
			}
			if err := checkLinkedUnobin(
				cmd, info.UnobinVersion, startupFormat, collector,
			); err != nil {
				return err
			}
			return doPrintGraph(cmd, info, format, collector.Diagnostics())
		},
	}
	cmd.Flags().StringVar(&formatValue, "format", "text",
		"Output format: text, json, unobin, dot.")
	return cmd
}

func doPrintGraph(
	cmd *cobra.Command,
	info Info,
	format graphprint.Format,
	diagnostics []diagnostic.Diagnostic,
) error {
	parsed, err := parseFactory(info)
	if err != nil {
		if format.Machine() {
			return cmdout.WriteCommandError(cmd, cmdout.Format(format), diagnostics, err)
		}
		return err
	}
	dag := parsed.dag
	out := cmd.OutOrStdout()
	switch format {
	case graphprint.FormatText:
		graphprint.Text(out, dag)
	case graphprint.FormatDOT:
		graphprint.DOT(out, dag, info.FactoryName)
	case graphprint.FormatJSON, graphprint.FormatUnobin:
		return cmdout.WriteDocument(
			out,
			cmdout.Format(format),
			graphprint.BuildDocument(dag, info.FactoryName, diagnostics),
		)
	}
	return nil
}

func newOutputCmd(info Info) *cobra.Command {
	var configPath string
	cmd := &cobra.Command{
		Use:   "output [name]",
		Short: "Print factory outputs from the current state",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			format, collector, err := beginCommandResult(cmd, info)
			if err != nil {
				return err
			}
			config, err := parseStackFile(configPath)
			if err != nil {
				return commandResultFailure(cmd, format, collector.Diagnostics(), err)
			}
			return doOutputWithFormat(
				cmd, info, config, configPath, args, format, collector.Diagnostics(),
			)
		},
	}
	ownStartupCheck(cmd)
	addStandardFormatFlag(cmd)
	cmd.Flags().StringVarP(&configPath, "config", "c", "",
		"Path to a stack file identifying the stack.")
	return cmd
}

func doOutputWithFormat(
	cmd *cobra.Command,
	info Info,
	config *parsedStack,
	configPath string,
	args []string,
	format cmdout.Format,
	diagnostics []diagnostic.Diagnostic,
) error {
	fail := func(err error) error {
		return commandResultFailure(cmd, format, diagnostics, err)
	}
	ctx, stop := commandSignalContext(cmd)
	defer stop()
	stateRT, err := loadStateRuntime(ctx, info, config, configPath)
	if err != nil {
		return fail(err)
	}
	stack := stateRT.stack
	store := stateRT.store
	snap, err := store.Current(ctx)
	if err != nil {
		return fail(err)
	}
	parsed, err := parseFactory(info)
	if err != nil {
		return fail(err)
	}
	sensitive := rootSensitiveOutputs(parsed)
	for _, name := range snap.SensitiveOutputs {
		sensitive[name] = true
	}
	if len(args) == 0 {
		if format.Machine() {
			return cmdout.WriteDocument(
				cmd.OutOrStdout(), format,
				buildOutputsResult(info, stack, snap.Outputs, sensitive, diagnostics),
			)
		}
		for _, k := range sortedMapKeys(snap.Outputs) {
			value := sensitivePlaceholder
			if !sensitive[k] {
				value = lang.RenderPretty(snap.Outputs[k])
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", k, value)
		}
		return nil
	}
	name := args[0]
	val, ok := snap.Outputs[name]
	if !ok {
		return fail(fmt.Errorf("no output %q", name))
	}
	if format.Machine() {
		return cmdout.WriteDocument(
			cmd.OutOrStdout(), format,
			buildOutputResult(info, stack, name, val, sensitive[name], diagnostics),
		)
	}
	if sensitive[name] {
		fmt.Fprintln(cmd.OutOrStdout(), sensitivePlaceholder)
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s\n", lang.RenderPretty(val))
	return nil
}
