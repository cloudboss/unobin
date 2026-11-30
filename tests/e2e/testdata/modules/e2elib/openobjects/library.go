package openobjects

import (
	"context"
	"os"

	"github.com/cloudboss/unobin/pkg/encoding/ub"
	"github.com/cloudboss/unobin/pkg/runtime"
	"github.com/cloudboss/unobin/pkg/sdk/cfg"
)

type Extras map[string]any

type Metadata struct {
	Name  string `ub:"name"`
	Extra Extras `ub:",remain"`
}

type Manifest struct {
	APIVersion string   `ub:"apiVersion"`
	Kind       string   `ub:"kind"`
	Metadata   Metadata `ub:"metadata"`
	Extra      Extras   `ub:",remain"`
}

type Configuration struct {
	Label string `ub:"label"`
	Extra Extras `ub:",remain"`
}

type Object struct {
	Optional *Metadata           `ub:"optional"`
	Items    []Metadata          `ub:"items"`
	Named    map[string]Metadata `ub:"named"`
	Path     string              `ub:"path"`
	Manifest Manifest            `ub:"manifest,sensitive"`
	Extra    Extras              `ub:",remain"`
}

type Output struct {
	Actual Manifest `ub:"actual,sensitive"`
	Extra  Extras   `ub:",remain"`
}

func Library() *runtime.Library {
	return &runtime.Library{
		Name:          "openobjects",
		Compatibility: runtime.LibraryCompatibility{RequiredAPI: "1.2"},
		Configuration: &cfg.ConfigurationType[*Configuration]{
			New: func() *Configuration { return &Configuration{Label: "default"} },
		},
		Resources: map[string]runtime.ResourceRegistration{
			"object": runtime.MakeResource[Object, *Output, *Configuration](
				runtime.ResourceDefinition[Object, *Output, *Configuration]{
					SchemaVersion: 1,
					Replace: runtime.Replacement[Object, *Output, *Configuration]{
						Fields: []runtime.AnyInputField[Object]{
							runtime.InputField(func(v *Object) *string { return &v.Path }),
						},
					},
				},
			),
		},
		DataSources: map[string]runtime.DataSourceRegistration{
			"object": runtime.MakeDataSource[Lookup, *Output, *Configuration](),
		},
		Actions: map[string]runtime.ActionRegistration{
			"object": runtime.MakeAction[Action, *Output, *Configuration](),
			"extras": runtime.MakeAction[ExtrasOnly, *ExtrasOnly, *Configuration](),
		},
	}
}

func (v *Object) Create(_ context.Context, config *Configuration) (*Output, error) {
	output := &Output{Actual: v.Manifest, Extra: Extras{"observed": v.Extra, "config": config.Extra}}
	data, err := ub.Marshal(output)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(v.Path, data, 0600); err != nil {
		return nil, err
	}
	return output, nil
}

func (v *Object) Read(
	_ context.Context, _ *Configuration, prior runtime.Prior[Object, *Output, *Configuration],
) (*Output, error) {
	return read(prior.Inputs.Path)
}

func (v *Object) Update(
	ctx context.Context, config *Configuration, _ runtime.Prior[Object, *Output, *Configuration],
) (*Output, error) {
	return v.Create(ctx, config)
}

func (v *Object) Delete(
	_ context.Context, _ *Configuration, prior runtime.Prior[Object, *Output, *Configuration],
) error {
	return os.Remove(prior.Inputs.Path)
}

type Lookup struct {
	Extra Extras `ub:",remain"`
	Path  string `ub:"path"`
}

func (v *Lookup) Read(_ context.Context, _ *Configuration) (*Output, error) { return read(v.Path) }

type Action struct {
	Manifest Manifest `ub:"manifest"`
}

func (v *Action) Run(_ context.Context, _ *Configuration) (*Output, error) {
	return &Output{Actual: v.Manifest, Extra: Extras{"ran": true}}, nil
}

func read(path string) (*Output, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, runtime.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var output Output
	if err := ub.Unmarshal(data, &output); err != nil {
		return nil, err
	}
	return &output, nil
}

type ExtrasOnly struct {
	Extra Extras `ub:",remain"`
}

func (v *ExtrasOnly) Run(_ context.Context, _ *Configuration) (*ExtrasOnly, error) {
	return &ExtrasOnly{Extra: Extras{"result": v.Extra}}, nil
}
