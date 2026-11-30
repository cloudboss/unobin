package openobjects

import (
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
)

func Library() *runtime.Library {
	return &runtime.Library{
		Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.2"},
		Configuration: &cfg.ConfigurationType[*Configuration]{
			New: func() *Configuration { return &Configuration{Label: "default"} },
		},
		Actions: map[string]runtime.ActionRegistration{
			"extras": runtime.MakeAction[ExtrasOnly, *ExtrasOnly, any](),
		},
		Resources: map[string]runtime.ResourceRegistration{
			"object": runtime.MakeResource[Input, *Output, any](
				runtime.ResourceDefinition[Input, *Output, any]{SchemaVersion: 1},
			),
		},
	}
}

type Key string
type Value any
type Extras map[Key]Value

type Manifest struct {
	Kind  string `ub:"kind"`
	Extra Extras `ub:",remain"`
}
type Input struct {
	Named    map[Key]Manifest `ub:"named"`
	Manifest Manifest         `ub:"manifest"`
	Extra    map[string]any   `ub:",remain"`
}
type Output struct {
	Actual Manifest       `ub:"actual"`
	Extra  map[string]any `ub:",remain"`
}

type ExtrasOnly struct {
	Extra map[string]any `ub:",remain"`
}
type Configuration struct {
	Label string         `ub:"label"`
	Extra map[string]any `ub:",remain"`
}
