package fuzzgen

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCursorExhaustedReturnsZeroValues(t *testing.T) {
	c := New(nil)
	assert.Equal(t, 0, c.Remaining())
	assert.Equal(t, byte(0), c.Byte())
	assert.False(t, c.Bool())
	assert.Equal(t, uint64(0), c.Uint64())
	assert.Equal(t, int64(0), c.Int64())
	assert.Equal(t, 0, c.Intn(10))
	assert.Equal(t, 0, c.Intn(0))
	assert.Equal(t, 0, c.Intn(-3))
	assert.Equal(t, 0, c.Count(5))
	assert.Equal(t, float64(0), c.Float64())
	assert.Empty(t, c.Bytes(8))
	assert.Empty(t, c.String(8))
	assert.Equal(t, "a", c.Ident(8))
	assert.Equal(t, "x", Pick(c, []string{"x", "y"}))
}

func TestCursorDeterministicDecoding(t *testing.T) {
	raw := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}
	c1 := New(raw)
	c2 := New(raw)

	assert.Equal(t, len(raw), c1.Remaining())
	assert.Equal(t, c1.Bool(), c2.Bool())
	assert.Equal(t, c1.Uint64(), c2.Uint64())
	assert.Equal(t, c1.Int64(), c2.Int64())
	assert.Equal(t, c1.Intn(7), c2.Intn(7))
	assert.Equal(t, c1.Bytes(4), c2.Bytes(4))
}

func TestCursorBoundsAndValidIdentifiers(t *testing.T) {
	raw := []byte{0xff, 0xfe, 0x00, 0x7f, 0x80, 0x42, 0x11, 0x99, 0xaa, 0xbb}
	c := New(raw)

	for range 16 {
		v := c.Intn(5)
		assert.GreaterOrEqual(t, v, 0)
		assert.Less(t, v, 5)
	}

	c = New(raw)
	for range 5 {
		id := c.Ident(12)
		require.NotEmpty(t, id)
		assert.LessOrEqual(t, len(id), 12)
		assert.True(t, id[0] >= 'a' && id[0] <= 'z', "ident %q must start with letter", id)
		assert.NotEqual(t, byte('-'), id[len(id)-1], "ident %q must not end with hyphen", id)
		for i := range len(id) {
			ch := id[i]
			valid := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-'
			assert.True(t, valid, "invalid ident byte %q in %q", ch, id)
		}
	}
}

func TestCursorFloat64ReadsIEEEBits(t *testing.T) {
	want := math.Pi
	bits := math.Float64bits(want)
	var buf [8]byte
	for i := range 8 {
		buf[i] = byte(bits >> (8 * i))
	}
	c := New(buf[:])
	assert.Equal(t, want, c.Float64())
}

func TestCursorCountBoundedByMaxAndRemaining(t *testing.T) {
	c := New([]byte{100, 1, 2})
	assert.LessOrEqual(t, c.Count(10), 2)
	assert.Equal(t, 0, New([]byte{5}).Count(0))
}

func TestCursorBytesAndStringClamped(t *testing.T) {
	c := New([]byte{50, 'h', 'e', 'l', 'l', 'o'})
	got := c.String(4)
	assert.Equal(t, "hell", got)
	assert.Equal(t, 1, c.Remaining())
	assert.Empty(t, c.Bytes(0))
}

func TestPickEmptyReturnsZero(t *testing.T) {
	c := New([]byte{3})
	assert.Equal(t, 0, Pick[int](c, nil))
}
