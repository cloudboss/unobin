package cfg

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/typecheck"
)

type viewAssumeRole struct {
	RoleArn    String
	ExternalID *String
}

type viewConfiguration struct {
	Region     String
	Profile    *String
	Enabled    *Boolean
	Retries    *Integer
	Ratio      *Number
	Tags       Map[String]
	Subnets    *List[String]
	AssumeRole *viewAssumeRole
}

type viewPlainAssumeRole struct {
	RoleARN    string `ub:"role-arn"`
	ExternalID *string
}

type viewPlainConfiguration struct {
	Region     string
	Profile    *string
	Retries    int64
	Ratio      float64
	Enabled    bool
	Tags       map[string]string
	Subnets    []string
	Opaque     any
	AssumeRole *viewPlainAssumeRole `ub:"assume-role"`
}

func TestViewBuildsFieldsDefaultsAndDigest(t *testing.T) {
	ct := &ConfigurationType[*viewConfiguration]{
		New: func() *viewConfiguration {
			return &viewConfiguration{
				Profile: &String{Default: "default"},
				Enabled: &Boolean{Default: false},
				Retries: &Integer{Default: 3},
				Ratio:   &Number{Default: 0.5},
				Subnets: &List[String]{
					Default: []String{{Value: "subnet-a"}},
				},
			}
		},
	}

	got, err := View(ct)
	require.NoError(t, err)

	assumeRole := typecheck.TObject([]typecheck.ObjectField{
		{Name: "role-arn", Type: typecheck.TString()},
		{Name: "external-id", Type: typecheck.TString(), Optional: true},
	})
	wantFields := []typecheck.ObjectField{
		{Name: "region", Type: typecheck.TString()},
		{Name: "profile", Type: typecheck.TString(), Optional: true, Defaulted: true},
		{Name: "enabled", Type: typecheck.TBoolean(), Optional: true, Defaulted: true},
		{Name: "retries", Type: typecheck.TInteger(), Optional: true, Defaulted: true},
		{Name: "ratio", Type: typecheck.TNumber(), Optional: true, Defaulted: true},
		{Name: "tags", Type: typecheck.TMap(typecheck.TString())},
		{Name: "subnets", Type: typecheck.TList(typecheck.TString()), Optional: true, Defaulted: true},
		{Name: "assume-role", Type: assumeRole, Optional: true},
	}
	wantDefaults := []lang.DefaultSpec{
		{Field: "input.profile", Value: "'default'"},
		{Field: "input.enabled", Value: "false"},
		{Field: "input.retries", Value: "3"},
		{Field: "input.ratio", Value: "0.5"},
		{Field: "input.subnets", Value: "['subnet-a']"},
	}
	require.Equal(t, wantFields, got.Fields)
	require.Equal(t, wantDefaults, got.Defaults)
	require.False(t, got.Empty)
	require.Equal(t, "github.com/cloudboss/unobin/pkg/sdk/cfg.viewConfiguration", got.Identity)
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{64}$`), got.SchemaDigest)

	again, err := View(ct)
	require.NoError(t, err)
	require.Equal(t, got.SchemaDigest, again.SchemaDigest)
}

type viewRequiredDefault struct {
	Profile String
}

func TestViewBuildsPlainFields(t *testing.T) {
	ct := &ConfigurationType[*viewPlainConfiguration]{
		New: func() *viewPlainConfiguration { return &viewPlainConfiguration{} },
	}

	got, err := View(ct)
	require.NoError(t, err)

	assumeRole := typecheck.TObject([]typecheck.ObjectField{
		{Name: "role-arn", Type: typecheck.TString()},
		{Name: "external-id", Type: typecheck.TString(), Optional: true},
	})
	wantFields := []typecheck.ObjectField{
		{Name: "region", Type: typecheck.TString()},
		{Name: "profile", Type: typecheck.TString(), Optional: true},
		{Name: "retries", Type: typecheck.TInteger()},
		{Name: "ratio", Type: typecheck.TNumber()},
		{Name: "enabled", Type: typecheck.TBoolean()},
		{Name: "tags", Type: typecheck.TMap(typecheck.TString())},
		{Name: "subnets", Type: typecheck.TList(typecheck.TString())},
		{Name: "opaque", Type: typecheck.TOpaque()},
		{Name: "assume-role", Type: assumeRole, Optional: true},
	}
	require.Equal(t, wantFields, got.Fields)
	require.Empty(t, got.Defaults)
	require.False(t, got.Empty)
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{64}$`), got.SchemaDigest)
}

func TestViewIgnoresDefaultOnRequiredWrapper(t *testing.T) {
	ct := &ConfigurationType[*viewRequiredDefault]{
		New: func() *viewRequiredDefault {
			return &viewRequiredDefault{Profile: String{Default: "default"}}
		},
	}

	got, err := View(ct)
	require.NoError(t, err)
	require.Equal(t, []typecheck.ObjectField{
		{Name: "profile", Type: typecheck.TString()},
	}, got.Fields)
	require.Empty(t, got.Defaults)
}

func TestViewEmptyConfigHasDigest(t *testing.T) {
	nilView, err := View(nil)
	require.NoError(t, err)
	require.False(t, nilView.Empty)
	require.Empty(t, nilView.SchemaDigest)

	type empty struct{}
	emptyView, err := View(&ConfigurationType[*empty]{New: func() *empty { return &empty{} }})
	require.NoError(t, err)
	require.True(t, emptyView.Empty)
	require.Regexp(t, regexp.MustCompile(`^[0-9a-f]{64}$`), emptyView.SchemaDigest)
}

func TestDigestViewIncludesConstraints(t *testing.T) {
	fields := []typecheck.ObjectField{{Name: "region", Type: typecheck.TString()}}
	defaults := []lang.DefaultSpec{{Field: "input.region", Value: "'us-west-2'"}}
	constraints := []lang.ConstraintSpec{
		{Kind: "predicate", When: "true", Require: "(@core.length(input.region) >= 1)"},
	}

	withoutConstraints := DigestView(fields, defaults, nil)
	withConstraints := DigestView(fields, defaults, constraints)

	require.NotEqual(t, withoutConstraints, withConstraints)
}

func TestOpenConfiguration(t *testing.T) {
	type Child struct {
		Name  string         `ub:"name"`
		Extra map[string]any `ub:",remain"`
	}
	type Configuration struct {
		Label *String        `ub:"label"`
		Child Object[Child]  `ub:"child"`
		Extra map[string]any `ub:",remain"`
	}
	registration := &ConfigurationType[*Configuration]{New: func() *Configuration {
		return &Configuration{Label: &String{Default: "default"}}
	}}
	view, err := View(registration)
	require.NoError(t, err)
	require.True(t, view.Open)
	require.False(t, view.Empty)
	require.Len(t, view.Fields, 2)
	require.True(t, view.Fields[1].Type.Open)
	require.NotEqual(t, DigestView(view.Fields, view.Defaults, nil), view.SchemaDigest)
	raw := map[string]any{
		"child": map[string]any{"name": "n", "data": int64(9007199254740993)},
		"Kind":  "extension", "extra": nil,
	}
	decoded, err := Decode(registration, raw)
	require.NoError(t, err)
	result := decoded.(*Configuration)
	require.Equal(t, "default", result.Label.Value)
	require.Equal(t, map[string]any{"Kind": "extension", "extra": nil}, result.Extra)
	require.Equal(t, map[string]any{"data": int64(9007199254740993)}, result.Child.Value.Extra)
	var prior Configuration
	require.NoError(t, DecodeHistorical(&prior, raw))
	require.Nil(t, prior.Label)
	require.Equal(t, result.Extra, prior.Extra)
	require.Equal(t, result.Child.Value, prior.Child.Value)
	require.NoError(t, ValidateConfigurationType(registration))
	fields := Describe(registration)
	require.Len(t, fields, 2)
	require.Equal(t, "open(object)", fields[1].Type)
}

func TestRemainderOnlyConfiguration(t *testing.T) {
	type Configuration struct {
		Extra map[string]any `ub:",remain"`
	}
	registration := &ConfigurationType[*Configuration]{
		New: func() *Configuration { return &Configuration{} },
	}
	view, err := View(registration)
	require.NoError(t, err)
	require.True(t, view.Open)
	require.False(t, view.Empty)
	require.Empty(t, view.Fields)
	decoded, err := Decode(registration, map[string]any{"null": nil})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"null": nil}, decoded.(*Configuration).Extra)
}

func TestViewSupportsNullAndAnyWrappers(t *testing.T) {
	type Configuration struct {
		Empty Null
		Data  Any
	}
	ct := &ConfigurationType[*Configuration]{
		New: func() *Configuration { return &Configuration{} },
	}
	got, err := View(ct)
	require.NoError(t, err)
	require.Equal(t, []typecheck.ObjectField{
		{Name: "empty", Type: typecheck.TNull()},
		{Name: "data", Type: typecheck.TOpaque()},
	}, got.Fields)
}

func TestDigestViewDistinguishesNestedContainerObjectFields(t *testing.T) {
	reqObj := typecheck.TObject([]typecheck.ObjectField{
		{Name: "host", Type: typecheck.TString(), Optional: false},
	})
	optObj := typecheck.TObject([]typecheck.ObjectField{
		{Name: "host", Type: typecheck.TString(), Optional: true},
	})
	openObj := typecheck.TObject([]typecheck.ObjectField{
		{Name: "host", Type: typecheck.TString(), Optional: false},
	})
	openObj.Open = true

	for _, tc := range []struct {
		name string
		a    typecheck.Type
		b    typecheck.Type
	}{
		{"list element optionality", typecheck.TList(reqObj), typecheck.TList(optObj)},
		{"map element optionality", typecheck.TMap(reqObj), typecheck.TMap(optObj)},
		{"optional element optionality", typecheck.TOptional(reqObj), typecheck.TOptional(optObj)},
		{"list element openness", typecheck.TList(reqObj), typecheck.TList(openObj)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d1 := DigestView([]typecheck.ObjectField{{Name: "items", Type: tc.a}}, nil, nil)
			d2 := DigestView([]typecheck.ObjectField{{Name: "items", Type: tc.b}}, nil, nil)
			require.NotEqual(t, d1, d2)
		})
	}
}
