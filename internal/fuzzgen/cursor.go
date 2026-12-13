// Package fuzzgen decodes structured values deterministically from raw fuzzer
// byte slices with zero external dependencies.
package fuzzgen

import (
	"encoding/binary"
	"math"
)

const (
	identFirst = "abcdefghijklmnopqrstuvwxyz"
	identRest  = "abcdefghijklmnopqrstuvwxyz0123456789-"
	identEnd   = "abcdefghijklmnopqrstuvwxyz0123456789"
)

type Cursor struct {
	data []byte
	pos  int
}

func New(data []byte) *Cursor {
	return &Cursor{data: data}
}

func (c *Cursor) Remaining() int {
	if c.pos >= len(c.data) {
		return 0
	}
	return len(c.data) - c.pos
}

func (c *Cursor) Byte() byte {
	if c.pos >= len(c.data) {
		return 0
	}
	b := c.data[c.pos]
	c.pos++
	return b
}

func (c *Cursor) Bool() bool {
	return c.Byte()&1 == 1
}

func (c *Cursor) Uint64() uint64 {
	var buf [8]byte
	for i := range buf {
		buf[i] = c.Byte()
	}
	return binary.LittleEndian.Uint64(buf[:])
}

func (c *Cursor) Int64() int64 {
	return int64(c.Uint64())
}

func (c *Cursor) Intn(n int) int {
	if n <= 1 {
		return 0
	}
	if n <= 256 {
		return int(c.Byte()) % n
	}
	return int(c.Uint64() % uint64(n))
}

func (c *Cursor) Count(maxCount int) int {
	if maxCount <= 0 || c.Remaining() == 0 {
		return 0
	}
	n := c.Intn(maxCount + 1)
	if rem := c.Remaining(); n > rem {
		return rem
	}
	return n
}

func (c *Cursor) Float64() float64 {
	return math.Float64frombits(c.Uint64())
}

func (c *Cursor) Bytes(maxLen int) []byte {
	if maxLen <= 0 || c.Remaining() == 0 {
		return nil
	}
	n := min(int(c.Byte()), maxLen, c.Remaining())
	out := make([]byte, n)
	copy(out, c.data[c.pos:c.pos+n])
	c.pos += n
	return out
}

func (c *Cursor) String(maxLen int) string {
	return string(c.Bytes(maxLen))
}

func (c *Cursor) Ident(maxLen int) string {
	if maxLen < 1 {
		maxLen = 1
	}
	length := 1 + c.Intn(maxLen)
	buf := make([]byte, length)
	buf[0] = identFirst[c.Intn(len(identFirst))]
	for i := 1; i < length-1; i++ {
		buf[i] = identRest[c.Intn(len(identRest))]
	}
	if length > 1 {
		buf[length-1] = identEnd[c.Intn(len(identEnd))]
	}
	return string(buf)
}

func Pick[T any](c *Cursor, items []T) T {
	var zero T
	if len(items) == 0 {
		return zero
	}
	return items[c.Intn(len(items))]
}
