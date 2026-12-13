package lang

import (
	"bytes"
	"math"
	"math/big"
	"testing"

	"github.com/cloudboss/unobin/internal/ubtest"
	"github.com/cloudboss/unobin/pkg/constraint"
)

const maxLangFuzzBytes = 8 << 10

func FuzzFormatIdempotence(f *testing.F) {
	ubtest.SeedFuzz(f, maxLangFuzzBytes, "testdata/ub/format/valid", "testdata/ub/canonical/valid")

	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > maxLangFuzzBytes {
			return
		}
		f1, err := ParseSource("fuzz.ub", src)
		if err != nil {
			return
		}
		for _, opts := range []FormatOptions{
			{},
			{MaxColumn: 40, WrapStrings: true},
		} {
			out1, err := FormatWith(f1, opts)
			if err != nil {
				t.Fatalf("FormatWith(%+v) failed on parsed source: %v", opts, err)
			}
			f2, err := ParseSource("fuzz.ub", out1)
			if err != nil {
				t.Fatalf(
					"FormatWith(%+v) produced unparseable output: %v\ninput:\n%s\noutput:\n%s",
					opts, err, src, out1,
				)
			}
			out2, err := FormatWith(f2, opts)
			if err != nil {
				t.Fatalf("second FormatWith(%+v) failed: %v", opts, err)
			}
			if !bytes.Equal(out1, out2) {
				t.Fatalf(
					"FormatWith(%+v) not idempotent:\nfirst:\n%s\nsecond:\n%s",
					opts, out1, out2,
				)
			}
		}
	})
}

func FuzzCompareIntFloat(f *testing.F) {
	edges := []struct {
		i int64
		v float64
	}{
		{0, 0},
		{0, math.Copysign(0, -1)},
		{math.MaxInt64, float64(math.MaxInt64)},
		{math.MaxInt64, math.Nextafter(float64(math.MaxInt64), 0)},
		{math.MinInt64, float64(math.MinInt64)},
		{math.MinInt64, math.Nextafter(float64(math.MinInt64), 0)},
		{1<<53 + 1, float64(1 << 53)},
		{-(1<<53 + 1), -float64(1 << 53)},
		{1, math.Inf(1)},
		{1, math.Inf(-1)},
		{1, math.SmallestNonzeroFloat64},
	}
	for _, e := range edges {
		f.Add(e.i, math.Float64bits(e.v))
	}

	f.Fuzz(func(t *testing.T, i int64, bits uint64) {
		v := math.Float64frombits(bits)
		if math.IsNaN(v) {
			return
		}
		got := CompareIntFloat(i, v)
		var want int
		switch {
		case math.IsInf(v, 1):
			want = -1
		case math.IsInf(v, -1):
			want = 1
		default:
			ri := new(big.Rat).SetInt64(i)
			rf := new(big.Rat).SetFloat64(v)
			want = ri.Cmp(rf)
		}
		if got != want {
			t.Fatalf("CompareIntFloat(%d, %g) = %d, want %d", i, v, got, want)
		}
	})
}

func FuzzStringFormat(f *testing.F) {
	formats := []string{
		constraint.FormatRegex,
		constraint.FormatIP,
		constraint.FormatCIDR,
		constraint.FormatBase64,
		constraint.FormatPositiveDuration,
		constraint.FormatDateTime,
		constraint.FormatJSON,
		constraint.FormatYAML,
		constraint.FormatInt64,
	}
	f.Add(uint8(0), "^[a-z]+$")
	f.Add(uint8(1), "127.0.0.1")
	f.Add(uint8(2), "10.0.0.0/8")
	f.Add(uint8(3), "aGVsbG8=")
	f.Add(uint8(4), "10s")
	f.Add(uint8(5), "2026-01-02T03:04:05Z")
	f.Add(uint8(6), `{"a":1}`)
	f.Add(uint8(7), "a: [1, 2]\n")
	f.Add(uint8(8), "-9223372036854775808")

	f.Fuzz(func(t *testing.T, idx uint8, s string) {
		if len(s) > maxLangFuzzBytes {
			return
		}
		name := formats[int(idx)%len(formats)]
		fn, ok := StringFormat(name)
		if !ok {
			t.Fatalf("missing StringFormat(%q)", name)
		}
		_ = fn(s)
	})
}
