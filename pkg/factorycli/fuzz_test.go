package factorycli

import (
	"bytes"
	"testing"

	"github.com/cloudboss/unobin/pkg/lang"
	"github.com/cloudboss/unobin/pkg/runtime"
)

func FuzzPinFile(f *testing.F) {
	f.Add([]byte("stack: {\n  state: local {}\n  encryption: noop {}\n}\n"))
	f.Add([]byte("stack: {\n  factory: {\n    pin: {\n      library-path: 'example.com/app'\n    }\n  }\n}\n"))
	f.Add([]byte("stack: {\n  # comment\n  inputs: { a: '''|\n    hello\n    ''' }\n}\n"))

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 8<<10 {
			return
		}
		out1, _, err := pinFile(src, "example.com/app", "v1.0.0", "rev123")
		if err != nil {
			return
		}
		if _, err := lang.ParseSource("stack.ub", out1); err != nil {
			t.Fatalf("pinFile emitted unparseable stack: %v\n%s", err, out1)
		}
		if _, err := lang.Canonicalize("stack.ub", out1); err != nil {
			t.Fatalf("pinFile output failed Canonicalize: %v\n%s", err, out1)
		}
		out2, action2, err := pinFile(out1, "example.com/app", "v1.0.0", "rev123")
		if err != nil {
			t.Fatalf("second pinFile failed: %v", err)
		}
		if action2 != pinActionAlreadyPinned || !bytes.Equal(out1, out2) {
			t.Fatalf("pinFile not idempotent: action=%q", action2)
		}
	})
}

func FuzzValidatePlanEncrypterRef(f *testing.F) {
	f.Add("aws", "endpoint-url", "https://evil.example")
	f.Add("aws", "assume-role-with-web-identity", "/etc/passwd")
	f.Add("aws", "assume-role", "arn:aws:iam::123:role/x")
	f.Add("aws", "profile", "prod")
	f.Add("gcp", "credentials-file", "/etc/passwd")
	f.Add("gcp", "impersonate-service-account", "sa@proj.iam.gserviceaccount.com")
	f.Add("aws", "region", "us-east-1")

	blocked := map[string]map[string]bool{
		"aws": {
			"endpoint-url":                  true,
			"endpoints":                     true,
			"http-proxy":                    true,
			"https-proxy":                   true,
			"custom-ca-bundle":              true,
			"shared-config-files":           true,
			"shared-credentials-files":      true,
			"assume-role-with-web-identity": true,
		},
		"gcp": {
			"endpoints":        true,
			"credentials-file": true,
			"universe-domain":  true,
		},
	}

	f.Fuzz(func(t *testing.T, section, key, value string) {
		if len(section) > 32 || len(key) > 64 || len(value) > 128 {
			return
		}
		ref := &runtime.StateRef{
			Name: "kms",
			Body: map[string]any{
				section: map[string]any{key: value},
			},
		}
		err := validatePlanEncrypterRef(ref)
		if value != "" && blocked[section][key] && err == nil {
			t.Fatalf("validatePlanEncrypterRef allowed untrusted override %s.%s=%q",
				section, key, value)
		}
	})
}
