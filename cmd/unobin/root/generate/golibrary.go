package generate

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/cloudboss/unobin/internal/cmdconfig"
	"github.com/cloudboss/unobin/internal/cmdout"
	"github.com/cloudboss/unobin/pkg/diagnostic"
	"github.com/cloudboss/unobin/pkg/filechange"
	"github.com/cloudboss/unobin/pkg/gogen"
	"github.com/cloudboss/unobin/pkg/gogen/tf"
)

var (
	golibraryCfg = &golibraryConfig{}
	GolibraryCmd = &cobra.Command{
		Use:   "golibrary",
		Short: "Generate a Go library skeleton from a TF provider schema",
		Args:  cobra.NoArgs,
		Long: "Generate a Go library from a Terraform provider schema.\n\n" +
			"The generated Go library contains typed structs with ub tags and\n" +
			"CRUD method stubs for every resource in the provider.\n\n" +
			"Examples:\n" +
			"  unobin generate golibrary --from tf --provider random " +
			"--go-module-path example.com/libraries/random\n" +
			"  unobin generate golibrary --from tf --provider aws -o ./aws-library " +
			"--go-module-path example.com/libraries/aws",

		RunE: func(cmd *cobra.Command, args []string) error {
			return runGenerate(cmd, golibraryCfg)
		},
	}
	newGoLibraryAdapter = func(cfg *golibraryConfig) gogen.SchemaAdapter {
		return tf.NewAdapter(&tf.CLIFetcher{}, cfg.provider, cfg.providerVersion)
	}
)

// SetGoLibraryAdapterForTest replaces schema adapter construction and returns a restore function.
func SetGoLibraryAdapterForTest(
	adapter func(provider, version string) gogen.SchemaAdapter,
) func() {
	previous := newGoLibraryAdapter
	newGoLibraryAdapter = func(cfg *golibraryConfig) gogen.SchemaAdapter {
		return adapter(cfg.provider, cfg.providerVersion)
	}
	return func() { newGoLibraryAdapter = previous }
}

type golibraryConfig struct {
	from            string
	provider        string
	providerVersion string
	output          string
	goModulePath    string
	replaceUnobin   string
}

func init() {
	GolibraryCmd.Flags().String("format", "text", cmdout.FormatHelp())
	GolibraryCmd.Flags().StringVar(&golibraryCfg.from, "from", "tf",
		"Schema source")
	GolibraryCmd.Flags().StringVar(&golibraryCfg.provider, "provider", "",
		"Terraform provider source (e.g., hashicorp/aws, ansible/ansible)")
	GolibraryCmd.Flags().StringVar(&golibraryCfg.providerVersion, "provider-version", "",
		"Terraform provider version constraint (e.g., \"~> 5.0\")")
	GolibraryCmd.Flags().StringVarP(&golibraryCfg.output, "output", "o", "",
		"Output directory for the generated Go library")
	GolibraryCmd.Flags().StringVar(&golibraryCfg.goModulePath, "go-module-path", "",
		"Go module path for go.mod (e.g., example.com/libraries/aws)")
	GolibraryCmd.Flags().StringVar(&golibraryCfg.replaceUnobin, "replace-unobin", "",
		"Local path to substitute for github.com/cloudboss/unobin via a go.mod replace directive")

	_ = GolibraryCmd.MarkFlagRequired("go-module-path")
}

func runGenerate(cmd *cobra.Command, cfg *golibraryConfig) error {
	format, err := cmdout.CommandFormat(cmd)
	if err != nil {
		return err
	}
	from := strings.ToLower(cfg.from)
	switch from {
	case "tf":
		if len(cfg.provider) == 0 {
			return cmdout.WriteOperationError(
				cmd, format, nil, fmt.Errorf("--provider is required when --from is 'tf'"),
			)
		}
	default:
		return cmdout.WriteOperationError(
			cmd, format, nil, fmt.Errorf("unsupported --from %q (supported: tf)", cfg.from),
		)
	}
	if len(cfg.goModulePath) == 0 {
		return cmdout.WriteOperationError(
			cmd, format, nil, fmt.Errorf("--go-module-path must not be empty"),
		)
	}

	replaceUnobin := cfg.replaceUnobin
	if len(replaceUnobin) != 0 {
		abs, err := filepath.Abs(replaceUnobin)
		if err != nil {
			return cmdout.WriteOperationError(cmd, format, nil, err)
		}
		replaceUnobin = abs
	}

	ctx := cmd.Context()
	adapter := newGoLibraryAdapter(cfg)

	out, err := gogen.Generate(ctx, adapter, gogen.Input{
		OutDir:        cfg.output,
		ModulePath:    cfg.goModulePath,
		ReplaceUnobin: replaceUnobin,
		UnobinVersion: cmdconfig.CLIVersion(),
		From:          cfg.from,
	})
	if err != nil {
		var files []filechange.Change
		if out != nil {
			files = out.Files
		}
		return cmdout.WriteOperationError(cmd, format, files, err)
	}
	if format.Machine() {
		return cmdout.WriteDocument(cmd.OutOrStdout(), format, goLibraryGenerationResult{
			Kind:          "go-library-generation-result",
			FormatVersion: 1,
			OutputDir:     out.OutDir,
			ModulePath:    out.ModulePath,
			Provider:      cfg.provider,
			Resources:     out.Resources,
			DataSources:   out.DataSources,
			Files:         out.Files,
			Diagnostics:   diagnostic.Normalize(nil),
		})
	}

	fmt.Fprintf(
		cmd.ErrOrStderr(),
		"Generated %s Go library for module %s (%d resources, %d data sources).\n",
		adapter.Name(), out.ModulePath, out.Resources, out.DataSources,
	)

	return nil
}

type goLibraryGenerationResult struct {
	Kind          string                  `json:"kind"           ub:"kind"`
	FormatVersion int                     `json:"format-version" ub:"format-version"`
	OutputDir     string                  `json:"output-dir"     ub:"output-dir"`
	ModulePath    string                  `json:"module-path"    ub:"module-path"`
	Provider      string                  `json:"provider"       ub:"provider"`
	Resources     int                     `json:"resources"      ub:"resources"`
	DataSources   int                     `json:"data-sources"   ub:"data-sources"`
	Files         []filechange.Change     `json:"files"          ub:"files"`
	Diagnostics   []diagnostic.Diagnostic `json:"diagnostics"    ub:"diagnostics"`
}
