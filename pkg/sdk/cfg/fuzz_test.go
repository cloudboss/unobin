package cfg

import (
	"math"
	"testing"

	"github.com/cloudboss/unobin/internal/fuzzgen"
)

type fuzzPlainConfig struct {
	Name  string  `ub:"name"`
	Count int64   `ub:"count"`
	Ratio float64 `ub:"ratio"`
	Flag  bool    `ub:"flag"`
}

type fuzzMixedWrapperConfig struct {
	Name  *String  `ub:"name"`
	Count *Integer `ub:"count"`
	Score *Number  `ub:"score"`
	Plain float64  `ub:"plain"`
}

func FuzzCfgDecodeAndHistorical(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10})
	f.Add([]byte{3, 9, 0, 1, 9, 1, 9, 2})

	keys := []string{"name", "count", "ratio", "score", "plain", "flag"}
	plainReg := &ConfigurationType[*fuzzPlainConfig]{
		New: func() *fuzzPlainConfig { return &fuzzPlainConfig{} },
	}
	mixedReg := &ConfigurationType[*fuzzMixedWrapperConfig]{
		New: func() *fuzzMixedWrapperConfig { return &fuzzMixedWrapperConfig{} },
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		cur := fuzzgen.New(raw)
		m := make(map[string]any)
		for range cur.Count(6) {
			k := fuzzgen.Pick(cur, keys)
			m[k] = randomCfgValue(cur)
		}

		if got, err := Decode(plainReg, m); err == nil {
			p := got.(*fuzzPlainConfig)
			if math.IsNaN(p.Ratio) || math.IsInf(p.Ratio, 0) {
				t.Fatalf("Decode(plain) accepted non-finite ratio: %v", p.Ratio)
			}
		}
		if got, err := Decode(mixedReg, m); err == nil {
			w := got.(*fuzzMixedWrapperConfig)
			if w.Score != nil && (math.IsNaN(w.Score.Value) || math.IsInf(w.Score.Value, 0)) {
				t.Fatalf("Decode(mixed) accepted non-finite wrapper score: %v", w.Score.Value)
			}
			if math.IsNaN(w.Plain) || math.IsInf(w.Plain, 0) {
				t.Fatalf("Decode(mixed) accepted non-finite plain float64: %v", w.Plain)
			}
		}
		var hist fuzzMixedWrapperConfig
		if err := DecodeHistorical(&hist, m); err == nil {
			if math.IsNaN(hist.Plain) || math.IsInf(hist.Plain, 0) {
				t.Fatalf("DecodeHistorical accepted non-finite plain float64: %v", hist.Plain)
			}
		}
	})
}

func randomCfgValue(cur *fuzzgen.Cursor) any {
	switch cur.Intn(8) {
	case 0:
		return nil
	case 1:
		return cur.Bool()
	case 2:
		return cur.Int64()
	case 3:
		return cur.Float64()
	case 4:
		return cur.String(10)
	case 5:
		return math.NaN()
	case 6:
		return math.Inf(1)
	default:
		return math.Inf(-1)
	}
}
