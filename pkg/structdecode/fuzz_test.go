package structdecode

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/cloudboss/unobin/internal/fuzzgen"
)

type fuzzDecodeTarget struct {
	Name   string         `ub:"name"`
	I8     int8           `ub:"i8"`
	I64    int64          `ub:"i64"`
	U16    uint16         `ub:"u16"`
	F32    float32        `ub:"f32"`
	F64    float64        `ub:"f64"`
	Flag   bool           `ub:"flag"`
	Wait   time.Duration  `ub:"wait"`
	Opt    *int32         `ub:"opt"`
	Items  []int64        `ub:"items"`
	Remain map[string]any `ub:",remain"`
}

func FuzzStructDecode(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	f.Add([]byte{0xff, 0x7f, 0x80, 0x00, 0x01, 0x02, 0x03, 0x04})

	fields := []string{"name", "i8", "i64", "u16", "f32", "f64", "flag", "wait", "opt", "items"}

	f.Fuzz(func(t *testing.T, raw []byte) {
		cur := fuzzgen.New(raw)
		inputs := make(map[string]any)
		n := cur.Count(8)
		for range n {
			key := fuzzgen.Pick(cur, fields)
			if cur.Intn(5) == 0 {
				key = cur.Ident(6)
			}
			inputs[key] = randomDecodeValue(cur)
		}

		var dst fuzzDecodeTarget
		err := Decode(&dst, inputs)
		if err != nil {
			return
		}
		if math.IsNaN(float64(dst.F32)) || math.IsInf(float64(dst.F32), 0) {
			t.Fatalf("Decode accepted non-finite float32: %v", dst.F32)
		}
		if math.IsNaN(dst.F64) || math.IsInf(dst.F64, 0) {
			t.Fatalf("Decode accepted non-finite float64: %v", dst.F64)
		}
	})
}

func randomDecodeValue(cur *fuzzgen.Cursor) any {
	switch cur.Intn(10) {
	case 0:
		return nil
	case 1:
		return cur.Bool()
	case 2:
		return cur.Int64()
	case 3:
		return cur.Uint64()
	case 4:
		return cur.Float64()
	case 5:
		return float32(cur.Float64())
	case 6:
		return json.Number(cur.String(12))
	case 7:
		return cur.String(12)
	case 8:
		n := cur.Count(4)
		items := make([]any, n)
		for i := range n {
			items[i] = cur.Int64()
		}
		return items
	default:
		return fuzzgen.Pick(cur, []any{math.NaN(), math.Inf(1), math.Inf(-1), "5s", "-1ms"})
	}
}
