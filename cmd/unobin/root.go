package main

import (
	"os"

	"github.com/cloudboss/unobin/cmd/unobin/root"
	"github.com/cloudboss/unobin/internal/cmdout"
)

func main() {
	rootCmd := root.NewRootCmd()
	if err := rootCmd.Execute(); err != nil {
		cmdout.PrintUnreportedError(rootCmd, err)
		os.Exit(1)
	}
}
