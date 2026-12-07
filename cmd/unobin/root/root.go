package root

import "github.com/spf13/cobra"

// NewRootCmd returns a fresh unobin CLI command tree with isolated flag state.
func NewRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "unobin",
		Short:         "Compile and manage unobin stacks",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(
		NewVersionCmd(),
		NewCheckCmd(),
		NewCompileCmd(),
		NewGenerateCmd(),
		NewFmtCmd(),
		NewPrintGraphCmd(),
		NewDepsCmd(),
		NewLSPCmd(),
	)
	return root
}
