package root

import (
	"bytes"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var FuzzCmd = newFuzzCmd()

type fuzzOptions struct {
	pkg      string
	pattern  string
	fuzzTime string
	race     bool
	goBin    string
	listOnly bool
}

type fuzzRunner func(name string, args []string, stdout, stderr io.Writer) error

type fuzzTarget struct {
	pkg  string
	name string
}

func newFuzzCmd() *cobra.Command {
	opts := &fuzzOptions{}
	cmd := &cobra.Command{
		Use:   "fuzz",
		Short: "Discover and run Go fuzz targets across packages",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runFuzz(*opts, cmd.OutOrStdout(), cmd.ErrOrStderr(), execCommand)
		},
	}
	cmd.Flags().StringVar(&opts.pkg, "pkg", "./...", "Go package pattern to scan.")
	cmd.Flags().StringVar(&opts.pattern, "pattern", "^Fuzz", "Regex matching fuzz target names.")
	cmd.Flags().StringVar(&opts.fuzzTime, "time", "15s", "Value passed to go test -fuzztime.")
	cmd.Flags().BoolVar(&opts.race, "race", false, "Enable the Go race detector.")
	cmd.Flags().StringVar(&opts.goBin, "go", "go", "Go executable to invoke.")
	cmd.Flags().BoolVar(&opts.listOnly, "list-only", false, "List matched targets without running.")
	return cmd
}

func execCommand(name string, args []string, stdout, stderr io.Writer) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

func runFuzz(opts fuzzOptions, stdout, stderr io.Writer, run fuzzRunner) error {
	if opts.goBin == "" {
		opts.goBin = "go"
	}
	if opts.pkg == "" {
		opts.pkg = "./..."
	}
	if opts.pattern == "" {
		opts.pattern = "^Fuzz"
	}
	if opts.fuzzTime == "" {
		opts.fuzzTime = "15s"
	}

	patterns := strings.Fields(opts.pkg)
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}
	listArgs := append([]string{"list"}, patterns...)
	var listOut bytes.Buffer
	if err := run(opts.goBin, listArgs, &listOut, stderr); err != nil {
		return fmt.Errorf("list packages %q: %w", opts.pkg, err)
	}
	pkgs := nonEmptyLines(listOut.String())

	var targets []fuzzTarget
	for _, pkg := range pkgs {
		var testList bytes.Buffer
		args := []string{"test", "-list", opts.pattern, pkg}
		if err := run(opts.goBin, args, &testList, stderr); err != nil {
			return fmt.Errorf("list fuzz targets in %s: %w", pkg, err)
		}
		for _, line := range nonEmptyLines(testList.String()) {
			if strings.HasPrefix(line, "Fuzz") {
				targets = append(targets, fuzzTarget{pkg: pkg, name: line})
			}
		}
	}

	if len(targets) == 0 {
		return fmt.Errorf("no fuzz targets matched %q in %q", opts.pattern, opts.pkg)
	}

	if opts.listOnly {
		for _, target := range targets {
			fmt.Fprintf(stdout, "%s %s\n", target.pkg, target.name)
		}
		return nil
	}

	started := time.Now()
	for i, target := range targets {
		fmt.Fprintf(
			stdout,
			"=== [%d/%d] Fuzzing %s :: %s (%s) ===\n",
			i+1, len(targets), target.pkg, target.name, opts.fuzzTime,
		)
		args := []string{
			"test",
			"-run=^$",
			"-fuzz=^" + target.name + "$",
			"-fuzztime=" + opts.fuzzTime,
		}
		if opts.race {
			args = append(args, "-race")
		}
		args = append(args, target.pkg)
		if err := run(opts.goBin, args, stdout, stderr); err != nil {
			return fmt.Errorf("fuzz %s %s: %w", target.pkg, target.name, err)
		}
	}
	fmt.Fprintf(
		stdout,
		"=== Completed %d fuzz target(s) in %s ===\n",
		len(targets), time.Since(started).Round(time.Millisecond),
	)
	return nil
}

func nonEmptyLines(text string) []string {
	var out []string
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}
