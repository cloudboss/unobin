package factorycli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/cloudboss/unobin/internal/cmdout"
	"github.com/cloudboss/unobin/pkg/check"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/runtime"
)

func newValidateCmd(info Info) *cobra.Command {
	var (
		configPath           string
		allowVersionMismatch bool
	)
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Check factory source and stack file without reading state or resources",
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
			target, targetErr := validationTarget(configPath)
			if targetErr != nil {
				if format.Machine() {
					return cmdout.WriteCommandError(
						cmd,
						format,
						collector.Diagnostics(),
						validationCommandFailure(configPath, targetErr),
					)
				}
				return targetErr
			}
			config, err := parseStackFile(configPath)
			if err == nil {
				err = verifyFactoryEnvelope(
					info, config, configPath, allowVersionMismatch,
				)
			}
			if err == nil {
				err = validateStack(info, config, configPath)
			}
			if format == cmdout.FormatText {
				if err != nil {
					return err
				}
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "OK")
				return err
			}
			diagnostics := diagnostic.Merge(
				collector.Diagnostics(),
				diagnostic.FromError(err, diagnostic.ConvertOptions{
					Path: validationPathMapper(configPath).Display,
				}),
			)
			ok := !hasDiagnosticErrors(diagnostics)
			if writeErr := cmdout.WriteDocument(
				cmd.OutOrStdout(),
				format,
				validationResult{
					Kind:          "validation-result",
					FormatVersion: 1,
					OK:            ok,
					Target:        target,
					Diagnostics:   diagnostics,
				},
			); writeErr != nil {
				return writeErr
			}
			if !ok {
				return cmdout.Reported(errValidationNegative)
			}
			return nil
		},
	}
	addStandardFormatFlag(cmd)
	cmd.Flags().StringVarP(&configPath, "config", "c", "",
		"Path to a stack file to validate alongside the factory source.")
	cmd.Flags().BoolVar(&allowVersionMismatch, "allow-version-mismatch", false,
		"Validate even when the stack file does not pin this binary's version.")
	return cmd
}

type validationResult struct {
	Kind          string                  `json:"kind"           ub:"kind"`
	FormatVersion int                     `json:"format-version" ub:"format-version"`
	OK            bool                    `json:"ok"             ub:"ok"`
	Target        targetDescriptor        `json:"target"         ub:"target"`
	Diagnostics   []diagnostic.Diagnostic `json:"diagnostics"    ub:"diagnostics"`
}

var errValidationNegative = errors.New("validation found errors")

func validationTarget(path string) (targetDescriptor, error) {
	if path == "" {
		return targetDescriptor{Path: "", Type: "stack"}, nil
	}
	if _, err := os.Stat(path); err != nil {
		return targetDescriptor{}, err
	}
	return targetDescriptor{Path: filepath.ToSlash(filepath.Clean(path)), Type: "stack"}, nil
}

func validationCommandFailure(path string, err error) error {
	if _, ok := errors.AsType[*os.PathError](err); ok {
		return cmdout.FailWithDiagnostics(
			cmdout.CodeIO,
			"could not inspect validation target",
			nil,
			[]diagnostic.Diagnostic{{
				Code:     "unobin.io",
				Severity: diagnostic.SeverityError,
				Message:  err.Error(),
				Path:     filepath.ToSlash(filepath.Clean(path)),
			}},
		)
	}
	return cmdout.Fail(cmdout.CodeFailed, "validate failed", err)
}

func validationPathMapper(path string) diagnostic.PathMapper {
	workingDir, _ := os.Getwd()
	absolute := path
	if !filepath.IsAbs(absolute) {
		absolute = filepath.Join(workingDir, absolute)
	}
	return diagnostic.PathMapper{
		WorkingDir: workingDir,
		Mappings: []diagnostic.PathMapping{{
			AbsoluteRoot: absolute,
			DisplayRoot:  filepath.ToSlash(filepath.Clean(path)),
		}},
	}
}

func hasDiagnosticErrors(diagnostics []diagnostic.Diagnostic) bool {
	for _, report := range diagnostics {
		if report.Severity == diagnostic.SeverityError {
			return true
		}
	}
	return false
}

func doValidate(cmd *cobra.Command, info Info, config *parsedStack, configPath string) error {
	if err := validateStack(info, config, configPath); err != nil {
		return err
	}
	_, err := fmt.Fprintln(cmd.OutOrStdout(), "OK")
	return err
}

func validateStack(info Info, config *parsedStack, configPath string) error {
	parsed, err := parseFactory(info)
	if err != nil {
		return err
	}
	assets, err := runnerAssetsFor(info)
	if err != nil {
		return err
	}
	// Validation re-proves the stack by running the deep checks the other
	// commands leave to the compiler.
	checker := check.NewSyntaxWithLibraryConfigSchemas(
		*parsed.syntaxBody,
		info.Libraries,
		info.LibraryConfigSchemas,
		assets.catalog,
		assets.rootAssetSetID,
	)
	if errs := checker.References(nil); errs.Len() > 0 {
		return errs.Err()
	}
	dag := checker.DAG()
	inputs, err := buildInputs(
		config,
		configPath,
		parsed,
		info.Libraries,
		info.LibraryConfigSchemas,
	)
	if err != nil {
		return err
	}
	if err := validateStateRefs(info, config, configPath); err != nil {
		return err
	}
	if _, err := dag.TopologicalOrder(); err != nil {
		return err
	}
	demand := &runtime.Executor{
		DAG:       dag,
		Libraries: info.Libraries,
		Inputs:    inputs,
	}
	assets.configureExecutor(demand)
	if err := demand.ValidateCompositeConstraints(); err != nil {
		return err
	}
	if err := demand.CheckLibraryConfigs(); err != nil {
		return err
	}
	return nil
}

func validateStateRefs(info Info, config *parsedStack, configPath string) error {
	registered, err := info.registered()
	if err != nil {
		return err
	}
	sc, err := parseStateConfig(config, configPath)
	if err != nil {
		return err
	}
	if sc.Backend != nil {
		bt, err := registered.lookupBackendType(sc.Backend)
		if err != nil {
			return err
		}
		decoded, err := decodeRefConfig(bt.Configuration, sc.Backend)
		if err != nil {
			return diagnostic.Context("state", err)
		}
		if err := validateRefConfig(decoded); err != nil {
			return diagnostic.Context("state", err)
		}
	}
	if sc.Encrypter == nil {
		sc.Encrypter = defaultEncryptionRef()
	}
	et, err := registered.lookupEncrypterType(sc.Encrypter)
	if err != nil {
		return err
	}
	decoded, err := decodeRefConfig(et.Configuration, sc.Encrypter)
	if err != nil {
		return diagnostic.Context("encryption", err)
	}
	if err := validateRefConfig(decoded); err != nil {
		return diagnostic.Context("encryption", err)
	}
	return nil
}
