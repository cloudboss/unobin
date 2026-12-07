package root

import (
	"github.com/spf13/cobra"

	"github.com/cloudboss/unobin/cmd/unobin/root/generate"
)

func NewGenerateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "generate",
		Short: "Generate code and scaffold libraries",
	}
	cmd.AddCommand(
		generate.NewGolibraryCmd(),
		generate.NewFactoryCmd(),
		generate.NewUblibraryCmd(),
	)
	return cmd
}
