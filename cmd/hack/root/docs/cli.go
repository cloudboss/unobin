package docs

import (
	"fmt"
	"os"
	"path/filepath"

	unobinroot "github.com/cloudboss/unobin/cmd/unobin/root"
	"github.com/cloudboss/unobin/pkg/docgen"
	ufs "github.com/cloudboss/unobin/pkg/fs"
	"github.com/spf13/cobra"
)

var (
	cliOut string
	CLICmd = &cobra.Command{
		Use:   "cli",
		Short: "Generate the unobin CLI reference as Markdown",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCLI(cmd, cliOut)
		},
	}
)

func init() {
	CLICmd.Flags().StringVarP(&cliOut, "out", "o", "docs/reference",
		"Directory to write the generated Markdown into.")
}

func runCLI(cmd *cobra.Command, outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	content := []byte(docgen.CLIReference(unobinroot.NewRootCmd()))
	path := filepath.Join(outDir, "cli.md")
	if err := ufs.WriteFileAtomic(path, content, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "wrote %s\n", path)
	return nil
}
