package lib0

import (
	"bytes"
	"errors"
	"testing"
)

func TestVarUintVectors(t *testing.T) {
	// Vectors from the lib0 encoding: 7 bits per byte, little endian, high bit = continue.
	cases := map[uint64][]byte{
		0:       {0x00},
		1:       {0x01},
		127:     {0x7f},
		128:     {0x80, 0x01},
		300:     {0xac, 0x02},
		16384:   {0x80, 0x80, 0x01},
		1 << 32: {0x80, 0x80, 0x80, 0x80, 0x10},
	}
	for n, want := range cases {
		var e Encoder
		e.WriteVarUint(n)
		if !bytes.Equal(e.Bytes(), want) {
			t.Errorf("encode %d = %x, want %x", n, e.Bytes(), want)
		}
		got, err := NewDecoder(want).ReadVarUint()
		if err != nil || got != n {
			t.Errorf("decode %x = %d, %v; want %d", want, got, err, n)
		}
	}
}

func TestRoundTripStringAndBytes(t *testing.T) {
	var e Encoder
	e.WriteVarString("kitchen é")
	e.WriteVarUint8Array([]byte{1, 2, 3})
	d := NewDecoder(e.Bytes())
	s, err := d.ReadVarString(100)
	if err != nil || s != "kitchen é" {
		t.Fatalf("string = %q, %v", s, err)
	}
	b, err := d.ReadVarUint8Array(100)
	if err != nil || !bytes.Equal(b, []byte{1, 2, 3}) {
		t.Fatalf("bytes = %v, %v", b, err)
	}
	if d.Remaining() != 0 {
		t.Fatalf("remaining = %d", d.Remaining())
	}
}

func TestDecoderRejectsBadInput(t *testing.T) {
	if _, err := NewDecoder(nil).ReadVarUint(); !errors.Is(err, ErrShort) {
		t.Errorf("empty: %v", err)
	}
	if _, err := NewDecoder([]byte{0x80}).ReadVarUint(); !errors.Is(err, ErrShort) {
		t.Errorf("truncated: %v", err)
	}
	long := bytes.Repeat([]byte{0xff}, 12)
	if _, err := NewDecoder(long).ReadVarUint(); !errors.Is(err, ErrOverflow) {
		t.Errorf("overflow: %v", err)
	}
	// declared length larger than the data, and larger than the caller's limit
	if _, err := NewDecoder([]byte{5, 1, 2}).ReadVarUint8Array(100); !errors.Is(err, ErrShort) {
		t.Errorf("short array: %v", err)
	}
	if _, err := NewDecoder([]byte{50}).ReadVarUint8Array(10); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
	if _, err := NewDecoder([]byte{2, 0xff, 0xfe}).ReadVarString(10); err == nil {
		t.Errorf("invalid utf-8 accepted")
	}
}

func FuzzDecoder(f *testing.F) {
	f.Add([]byte{0x80, 0x01, 3, 'a', 'b', 'c'})
	f.Fuzz(func(t *testing.T, b []byte) {
		d := NewDecoder(b)
		for i := 0; i < 8; i++ {
			_, _ = d.ReadVarUint()
			_, _ = d.ReadVarString(1 << 10)
			_, _ = d.ReadVarUint8Array(1 << 10)
		}
	})
}
