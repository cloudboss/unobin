package libraryapi

import "testing"

func FuzzLibraryAPIParseAndDescriptor(f *testing.F) {
	f.Add("1.0", descriptorJSON)
	f.Add("0.1", []byte(`{"format-version":1,"implemented-apis":["1.0"],"generator-api":"1.0"}`))
	f.Add("2.10", []byte(`{"format-version":1,"implemented-apis":["1.0","2.10"],"generator-api":"2.10"}`))
	f.Add("1.01", []byte(`{}`))

	f.Fuzz(func(t *testing.T, version string, rawDesc []byte) {
		if len(version) > 64 || len(rawDesc) > 8<<10 {
			return
		}
		if parsed, err := Parse(version); err == nil {
			reparsed, err := Parse(parsed.String())
			if err != nil || reparsed != parsed {
				t.Fatalf("Parse(%q) -> %q failed inverse: %v", version, parsed.String(), err)
			}
		}
		desc, err := decodeDescriptor(rawDesc)
		if err != nil {
			return
		}
		_ = Check(version, desc)
	})
}
