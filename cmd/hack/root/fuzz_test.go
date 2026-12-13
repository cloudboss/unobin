package root

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunFuzzDiscoversAndExecutesTargets(t *testing.T) {
	var calls [][]string
	runner := func(name string, args []string, stdout, _ io.Writer) error {
		calls = append(calls, append([]string{name}, args...))
		switch {
		case len(args) >= 1 && args[0] == "list":
			fmt.Fprintln(stdout, "example.com/p/a")
			fmt.Fprintln(stdout, "example.com/p/b")
			return nil
		case len(args) >= 2 && args[0] == "test" && args[1] == "-list":
			pkg := args[len(args)-1]
			if pkg == "example.com/p/a" {
				fmt.Fprintln(stdout, "TestNormal")
				fmt.Fprintln(stdout, "FuzzAlpha")
				fmt.Fprintln(stdout, "FuzzBeta")
				fmt.Fprintln(stdout, "ok  \texample.com/p/a\t0.001s")
			}
			return nil
		default:
			return nil
		}
	}

	var stdout, stderr bytes.Buffer
	err := runFuzz(fuzzOptions{
		pkg:      "./...",
		pattern:  "^Fuzz",
		fuzzTime: "10s",
		race:     true,
		goBin:    "go",
	}, &stdout, &stderr, runner)
	require.NoError(t, err)

	expected := [][]string{
		{"go", "list", "./..."},
		{"go", "test", "-list", "^Fuzz", "example.com/p/a"},
		{"go", "test", "-list", "^Fuzz", "example.com/p/b"},
		{"go", "test", "-run=^$", "-fuzz=^FuzzAlpha$", "-fuzztime=10s", "-race", "example.com/p/a"},
		{"go", "test", "-run=^$", "-fuzz=^FuzzBeta$", "-fuzztime=10s", "-race", "example.com/p/a"},
	}
	assert.Equal(t, expected, calls)
	assert.Contains(t, stdout.String(), "FuzzAlpha")
	assert.Contains(t, stdout.String(), "FuzzBeta")
}

func TestRunFuzzListOnlySkipsExecution(t *testing.T) {
	var calls [][]string
	runner := func(name string, args []string, stdout, _ io.Writer) error {
		calls = append(calls, append([]string{name}, args...))
		if len(args) >= 1 && args[0] == "list" {
			fmt.Fprintln(stdout, "example.com/p/a")
			return nil
		}
		fmt.Fprintln(stdout, "FuzzOnly")
		return nil
	}

	var stdout, stderr bytes.Buffer
	err := runFuzz(fuzzOptions{
		pkg:      "./pkg/a",
		pattern:  "^Fuzz",
		fuzzTime: "5s",
		goBin:    "go",
		listOnly: true,
	}, &stdout, &stderr, runner)
	require.NoError(t, err)
	assert.Equal(t, [][]string{
		{"go", "list", "./pkg/a"},
		{"go", "test", "-list", "^Fuzz", "example.com/p/a"},
	}, calls)
	assert.Equal(t, "example.com/p/a FuzzOnly\n", stdout.String())
}

func TestRunFuzzAcceptsMultipleSpaceSeparatedPackages(t *testing.T) {
	var calls [][]string
	runner := func(name string, args []string, stdout, _ io.Writer) error {
		calls = append(calls, append([]string{name}, args...))
		if len(args) >= 1 && args[0] == "list" {
			fmt.Fprintln(stdout, "example.com/p/a")
			return nil
		}
		fmt.Fprintln(stdout, "FuzzMulti")
		return nil
	}

	var stdout, stderr bytes.Buffer
	err := runFuzz(fuzzOptions{
		pkg:      "./pkg/a ./pkg/b",
		pattern:  "^Fuzz",
		fuzzTime: "5s",
		goBin:    "go",
		listOnly: true,
	}, &stdout, &stderr, runner)
	require.NoError(t, err)
	assert.Equal(t, []string{"go", "list", "./pkg/a", "./pkg/b"}, calls[0])
}

func TestRunFuzzStopsOnTargetFailure(t *testing.T) {
	runner := func(_ string, args []string, stdout, _ io.Writer) error {
		if len(args) >= 1 && args[0] == "list" {
			fmt.Fprintln(stdout, "example.com/p/a")
			return nil
		}
		if len(args) >= 2 && args[1] == "-list" {
			fmt.Fprintln(stdout, "FuzzBoom")
			return nil
		}
		if strings.Contains(strings.Join(args, " "), "-fuzz=^FuzzBoom$") {
			return errors.New("fuzz failure")
		}
		return nil
	}

	var stdout, stderr bytes.Buffer
	err := runFuzz(fuzzOptions{
		pkg:      "./...",
		pattern:  "^Fuzz",
		fuzzTime: "5s",
		goBin:    "go",
	}, &stdout, &stderr, runner)
	require.ErrorContains(t, err, "FuzzBoom")
}

func TestRunFuzzFailsWhenNoTargetsMatch(t *testing.T) {
	runner := func(_ string, args []string, stdout, _ io.Writer) error {
		if len(args) >= 1 && args[0] == "list" {
			fmt.Fprintln(stdout, "example.com/p/a")
		}
		return nil
	}

	var stdout, stderr bytes.Buffer
	err := runFuzz(fuzzOptions{
		pkg:      "./...",
		pattern:  "^FuzzMissing",
		fuzzTime: "5s",
		goBin:    "go",
	}, &stdout, &stderr, runner)
	require.ErrorContains(t, err, "no fuzz targets matched")
}
