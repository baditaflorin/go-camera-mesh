// Package lib0 is the small part of the lib0 binary encoding that y-protocols
// uses on the wire: variable-length unsigned integers, byte arrays and strings.
package lib0

import (
	"errors"
	"unicode/utf8"
)

// ErrShort is returned when a message ends in the middle of a value.
var ErrShort = errors.New("lib0: message too short")

// ErrOverflow is returned for an integer that does not fit in 53 bits (what a JS peer can send).
var ErrOverflow = errors.New("lib0: varuint overflow")

// ErrTooLarge is returned when a declared length exceeds the caller's limit.
var ErrTooLarge = errors.New("lib0: declared length too large")

// Encoder appends values to a buffer.
type Encoder struct{ buf []byte }

// Bytes returns the encoded message.
func (e *Encoder) Bytes() []byte { return e.buf }

// WriteVarUint writes n in lib0's 7-bits-per-byte little-endian form.
func (e *Encoder) WriteVarUint(n uint64) {
	for n > 0x7f {
		e.buf = append(e.buf, byte(n&0x7f)|0x80)
		n >>= 7
	}
	e.buf = append(e.buf, byte(n))
}

// WriteVarUint8Array writes a length-prefixed byte slice.
func (e *Encoder) WriteVarUint8Array(b []byte) {
	e.WriteVarUint(uint64(len(b)))
	e.buf = append(e.buf, b...)
}

// WriteVarString writes a length-prefixed UTF-8 string.
func (e *Encoder) WriteVarString(s string) { e.WriteVarUint8Array([]byte(s)) }

// Decoder reads values from a message. Every read is bounds-checked.
type Decoder struct {
	buf []byte
	pos int
}

// NewDecoder returns a decoder over b.
func NewDecoder(b []byte) *Decoder { return &Decoder{buf: b} }

// Remaining is the number of unread bytes.
func (d *Decoder) Remaining() int { return len(d.buf) - d.pos }

// ReadVarUint reads a variable-length unsigned integer (at most 53 bits).
func (d *Decoder) ReadVarUint() (uint64, error) {
	var n uint64
	var shift uint
	for {
		if d.pos >= len(d.buf) {
			return 0, ErrShort
		}
		b := d.buf[d.pos]
		d.pos++
		n |= uint64(b&0x7f) << shift
		if b < 0x80 {
			if n > 1<<53 {
				return 0, ErrOverflow
			}
			return n, nil
		}
		shift += 7
		if shift > 49 {
			return 0, ErrOverflow
		}
	}
}

// ReadVarUint8Array reads a length-prefixed byte slice of at most max bytes.
// The result aliases the message buffer.
func (d *Decoder) ReadVarUint8Array(max int) ([]byte, error) {
	n, err := d.ReadVarUint()
	if err != nil {
		return nil, err
	}
	if n > uint64(max) {
		return nil, ErrTooLarge
	}
	if uint64(d.Remaining()) < n {
		return nil, ErrShort
	}
	out := d.buf[d.pos : d.pos+int(n)]
	d.pos += int(n)
	return out, nil
}

// ReadVarString reads a length-prefixed string of at most max bytes; it must be valid UTF-8.
func (d *Decoder) ReadVarString(max int) (string, error) {
	b, err := d.ReadVarUint8Array(max)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(b) {
		return "", errors.New("lib0: string is not valid UTF-8")
	}
	return string(b), nil
}
