package yamlformats

import (
	"github.com/cloudboss/unobin/pkg/constraint"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
)

type Manifest struct {
	YAML *string
}

func (m Manifest) Constraints() []constraint.Constraint {
	return []constraint.Constraint{
		constraint.Must(constraint.IsFormat(m.YAML, constraint.FormatYAML)).Message("YAML format"),
		constraint.Must(constraint.Expr(
			"@core.is-format(input.yaml, 'ya' + 'ml')", constraint.Bind("yaml", m.YAML),
		)).Message("YAML expression"),
	}
}

func Library() *runtime.Library {
	return &runtime.Library{
		Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.2"},
		Configuration: &cfg.ConfigurationType[*Manifest]{
			New: func() *Manifest { return &Manifest{} },
		},
		Resources: map[string]runtime.ResourceRegistration{
			"object": runtime.MakeResource[Manifest, *Manifest, *Manifest](
				runtime.ResourceDefinition[Manifest, *Manifest, *Manifest]{SchemaVersion: 1},
			),
		},
	}
}
