package runtime

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type singleConvertOutput struct {
	Rows  []string
	Extra map[string]any `ub:",remain"`
}

type singleConvertResource struct {
	Name string
	out  *singleConvertOutput
}

func (r *singleConvertResource) Create(_ context.Context, _ any) (*singleConvertOutput, error) {
	return r.out, nil
}

func (r *singleConvertResource) Read(
	_ context.Context, _ any, _ Prior[singleConvertResource, *singleConvertOutput, any],
) (*singleConvertOutput, error) {
	return r.out, nil
}

func (r *singleConvertResource) Update(
	_ context.Context, _ any, _ Prior[singleConvertResource, *singleConvertOutput, any],
) (*singleConvertOutput, error) {
	return r.out, nil
}

func (r *singleConvertResource) Delete(
	_ context.Context, _ any, _ Prior[singleConvertResource, *singleConvertOutput, any],
) error {
	return nil
}

type singleConvertAction struct {
	Name string
	out  *singleConvertOutput
}

func (a *singleConvertAction) Run(_ context.Context, _ any) (*singleConvertOutput, error) {
	return a.out, nil
}

type singleConvertData struct {
	Name string
	out  *singleConvertOutput
}

func (d *singleConvertData) Read(_ context.Context, _ any) (*singleConvertOutput, error) {
	return d.out, nil
}

type wrappedResourceSpy struct {
	ResourceRegistration
	reads int
}

func (w *wrappedResourceSpy) Read(
	ctx context.Context, receiver, cfg any, prior resourcePrior,
) (any, error) {
	w.reads++
	return w.ResourceRegistration.Read(ctx, receiver, cfg, prior)
}

func TestCallResourceValidatesAndMapsOnce(t *testing.T) {
	rows := make([]string, 256)
	for i := range rows {
		rows[i] = fmt.Sprint(i)
	}
	out := &singleConvertOutput{Rows: rows}
	reg := MakeResourceWith[singleConvertResource, *singleConvertOutput, any](
		ResourceDefinition[singleConvertResource, *singleConvertOutput, any]{SchemaVersion: 1},
		func() *singleConvertResource { return &singleConvertResource{out: out} },
	)

	// Public Create still returns the concrete typed output struct.
	raw, err := reg.Create(t.Context(), reg.NewReceiver(), nil)
	require.NoError(t, err)
	assert.Same(t, out, raw)

	// Internal helpers convert and validate resources, actions, and data sources in one pass.
	mapped, err := callResourceCreate(t.Context(), reg, reg.NewReceiver(), nil)
	require.NoError(t, err)
	gotRows, ok := mapped["rows"].([]any)
	require.True(t, ok)
	require.Len(t, gotRows, len(rows))
	assert.Equal(t, "255", gotRows[255])

	updated, err := callResourceUpdate(t.Context(), reg, reg.NewReceiver(), nil, resourcePrior{})
	require.NoError(t, err)
	assert.Equal(t, mapped, updated)

	actionReg := MakeActionWith[singleConvertAction, *singleConvertOutput, any](
		func() *singleConvertAction { return &singleConvertAction{out: out} },
	)
	actionOut, err := callActionRun(t.Context(), actionReg, actionReg.NewReceiver(), nil)
	require.NoError(t, err)
	assert.Equal(t, mapped, actionOut)

	dataReg := MakeDataSourceWith[singleConvertData, *singleConvertOutput, any](
		func() *singleConvertData { return &singleConvertData{out: out} },
	)
	dataOut, err := callDataSourceRead(t.Context(), dataReg, dataReg.NewReceiver(), nil)
	require.NoError(t, err)
	assert.Equal(t, mapped, dataOut)

	// Remainder collision with declared input is still rejected.
	conflict := &singleConvertOutput{Extra: map[string]any{"name": "clash"}}
	conflictReg := MakeResourceWith[singleConvertResource, *singleConvertOutput, any](
		ResourceDefinition[singleConvertResource, *singleConvertOutput, any]{SchemaVersion: 1},
		func() *singleConvertResource { return &singleConvertResource{out: conflict} },
	)
	_, err = callResourceCreate(t.Context(), conflictReg, conflictReg.NewReceiver(), nil)
	require.ErrorContains(t, err, `output remainder key "name" conflicts with declared input`)

	// Wrapper embedding ResourceRegistration is never bypassed.
	spy := &wrappedResourceSpy{ResourceRegistration: reg}
	_, err = callResourceRead(t.Context(), spy, spy.NewReceiver(), nil, resourcePrior{})
	require.NoError(t, err)
	assert.Equal(t, 1, spy.reads)

	// Single-pass conversion allocates substantially fewer objects than validate + mapify.
	receiver := reg.NewReceiver()
	ctx := t.Context()
	singleAllocs := testing.AllocsPerRun(20, func() {
		_, err := callResourceCreate(ctx, reg, receiver, nil)
		if err != nil {
			t.Fatal(err)
		}
	})
	doubleAllocs := testing.AllocsPerRun(20, func() {
		res, err := reg.Create(ctx, receiver, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mapify(res); err != nil {
			t.Fatal(err)
		}
	})
	assert.Less(t, singleAllocs, doubleAllocs*0.7)
}
