package root

import (
	"github.com/spf13/cobra"

	"github.com/cloudboss/unobin/cmd/unobin/root/deps"
)

func NewDepsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "deps",
		Short: "Manage a factory's dependencies",
		Long: `Manage dependency floors in project.ub and selected versions in project-lock.ub.

A factory or UB library writes imports in .ub source. The project records
its direct dependency floors, and project-lock records the versions and source
hashes the compiler should use.`,
	}
	cmd.AddCommand(
		deps.NewSyncCmd(),
		deps.NewListCmd(),
		deps.NewVerifyCmd(),
		deps.NewCleanCmd(),
		deps.NewGetCmd(),
	)
	return cmd
}
