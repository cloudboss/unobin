package root

import (
	"fmt"
	"os"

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

func openLSPOutput(path string, flag string) (*os.File, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.Create(path)
	if err != nil {
		return nil, diagnostic.Context(fmt.Sprintf("open %s path", flag), err)
	}
	return file, nil
}
