package root

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/lsp"
)

type lspConfig struct {
	tracePath string
	logPath   string
}

// NewLSPCmd returns a command that runs the Unobin language server.
func NewLSPCmd() *cobra.Command {
	cfg := &lspConfig{}
	cmd := &cobra.Command{
		Use:   "lsp",
		Short: "Run the Unobin language server over stdio",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runLSP(cmd, cfg)
		},
	}
	cmd.Flags().StringVar(&cfg.tracePath, "trace", "", "write JSON-RPC trace log")
	cmd.Flags().StringVar(&cfg.logPath, "log", "", "write server log")
	return cmd
}

func runLSP(cmd *cobra.Command, cfg *lspConfig) (err error) {
	if err := checkLSPOutputPaths(cfg.tracePath, cfg.logPath); err != nil {
		return err
	}
	options := lsp.Options{Version: cliVersion()}
	traceFile, err := openLSPOutput(cfg.tracePath, "--trace")
	if err != nil {
		return err
	}
	if traceFile != nil {
		defer func() {
			if closeErr := traceFile.Close(); err == nil {
				err = closeErr
			}
		}()
		options.Trace = traceFile
	}
	logFile, err := openLSPOutput(cfg.logPath, "--log")
	if err != nil {
		return err
	}
	if logFile != nil {
		defer func() {
			if closeErr := logFile.Close(); err == nil {
				err = closeErr
			}
		}()
		options.Log = logFile
	}
	return lsp.ServeWithOptions(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout(), options)
}

func checkLSPOutputPaths(tracePath, logPath string) error {
	if tracePath == "" || logPath == "" {
		return nil
	}
	traceAbs, err := filepath.Abs(tracePath)
	if err == nil {
		logAbs, err2 := filepath.Abs(logPath)
		if err2 == nil && traceAbs == logAbs {
			return fmt.Errorf("--trace and --log cannot point to the same path: %s", tracePath)
		}
	}
	traceInfo, err1 := os.Stat(tracePath)
	logInfo, err2 := os.Stat(logPath)
	if err1 == nil && err2 == nil && os.SameFile(traceInfo, logInfo) {
		return fmt.Errorf("--trace and --log cannot point to the same file: %s", tracePath)
	}
	return nil
}

func openLSPOutput(path string, flag string) (*os.File, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, diagnostic.Context(fmt.Sprintf("open %s path", flag), err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, diagnostic.Context(fmt.Sprintf("chmod %s path", flag), err)
	}
	return file, nil
}
