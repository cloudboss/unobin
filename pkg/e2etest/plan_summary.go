package e2etest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudboss/unobin/pkg/encrypters"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/encrypt"
)

type planSummary struct {
	FormatVersion int                `json:"format-version"`
	Factory       runtime.FactoryRef `json:"factory"`
	Stack         string             `json:"stack"`
	Parallelism   int                `json:"parallelism,omitempty"`
	Destroy       bool               `json:"destroy,omitempty"`
	Steps         []planStepSummary  `json:"steps"`
}

type planStepSummary struct {
	Address  string         `json:"address"`
	Kind     string         `json:"kind"`
	Decision string         `json:"decision"`
	Inputs   map[string]any `json:"inputs,omitempty"`
}

func comparePlanSummaries(
	caseDir string,
	workspace string,
	checks []PlanSummaryCheck,
	doUpdate bool,
) error {
	for _, check := range checks {
		body, err := planSummaryJSON(workspace, check.Path, check.IncludeInputs, check.Full)
		if err != nil {
			return err
		}
		if err := compareOptionalGolden(caseDir, check.Path, check.Want, body, doUpdate); err != nil {
			return err
		}
	}
	return nil
}

func planSummaryJSON(
	workspace string,
	relPath string,
	includeInputs bool,
	full bool,
) (string, error) {
	path := filepath.Join(workspace, filepath.FromSlash(relPath))
	body, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read plan %s: %w", relPath, err)
	}
	pf, err := runtime.OpenPlan(context.Background(), body, planSummaryEncrypter)
	if err != nil {
		return "", fmt.Errorf("open plan %s: %w", relPath, err)
	}
	if full {
		return fullPlanJSON(pf)
	}
	summary := summarizePlan(pf, includeInputs)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(summary); err != nil {
		return "", err
	}
	return out.String(), nil
}

func fullPlanJSON(pf *runtime.PlanFile) (string, error) {
	body, err := json.Marshal(pf)
	if err != nil {
		return "", err
	}
	root, err := decodeJSONLine(string(body))
	if err != nil {
		return "", err
	}
	if factory, ok := jsonField(root, "factory"); ok {
		if err := normalizeRevisionField(factory, "content-revision", "<revision>"); err != nil {
			return "", err
		}
	}
	if pf.StateRev != "" {
		if err := normalizeNonEmptyString(root, "state-rev", func(string) string {
			return "<revision>"
		}); err != nil {
			return "", err
		}
	}
	if err := normalizeTimeField(root, "generated-at"); err != nil {
		return "", err
	}
	var normalized strings.Builder
	if err := writeJSONNode(&normalized, root); err != nil {
		return "", err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, []byte(normalized.String()), "", "  "); err != nil {
		return "", err
	}
	out.WriteByte('\n')
	return out.String(), nil
}

func planSummaryEncrypter(_ context.Context, ref *runtime.StateRef) (encrypt.Encrypter, error) {
	if ref != nil && ref.Name != "noop" {
		return nil, fmt.Errorf("unsupported plan encrypter %s", ref.Name)
	}
	return encrypters.Noop{}, nil
}

func summarizePlan(pf *runtime.PlanFile, includeInputs bool) planSummary {
	factory := pf.Factory
	factory.ContentRevision = "<revision>"
	steps := make([]planStepSummary, 0, len(pf.Steps))
	for _, step := range pf.Steps {
		summary := planStepSummary{
			Address:  step.Address,
			Kind:     string(step.Kind),
			Decision: string(step.Decision),
		}
		if includeInputs {
			summary.Inputs = step.Inputs
		}
		steps = append(steps, summary)
	}
	return planSummary{
		FormatVersion: pf.FormatVersion,
		Factory:       factory,
		Stack:         pf.Stack,
		Parallelism:   pf.Parallelism,
		Destroy:       pf.Destroy,
		Steps:         steps,
	}
}
