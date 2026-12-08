// Package secure is the optional room password: it seals and opens the `cam`
// awareness field with a key derived from the password, so a peer that only knows the
// room id can neither read nor forge anything. See PROTOCOL.md, "Room password".
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"unicode"
)

const (
	// Iterations is the PBKDF2-HMAC-SHA256 work factor (the page uses the same).
	Iterations  = 100_000
	saltPrefix  = "camera-mesh/v1/"
	ivLen       = 12
	maxSealed   = 256 << 10 // characters of base64 accepted for one state
	MinPassword = 8
	MaxPassword = 64
)

// Errors a caller can tell apart to explain a dropped state to the user.
var (
	ErrNeedPassword = errors.New("the peer's data is password protected but no password was given")
	ErrBadPassword  = errors.New("the peer's data does not match this password")
)

// ValidPassword reports whether p is acceptable: 8 to 64 characters, no control characters.
func ValidPassword(p string) error {
	n := 0
	for _, r := range p {
		n++
		if unicode.IsControl(r) {
			return errors.New("password must not contain control characters")
		}
	}
	if n < MinPassword || n > MaxPassword {
		return fmt.Errorf("password must be %d to %d characters", MinPassword, MaxPassword)
	}
	return nil
}

// Key seals and opens states for one room.
type Key struct {
	gcm cipher.AEAD
	aad []byte
}

// Derive builds the key for a room: PBKDF2-HMAC-SHA256(password, "camera-mesh/v1/"+roomID, 100000)
// used as an AES-256-GCM key. The room id is also the associated data of every message.
func Derive(password, roomID string) (*Key, error) {
	if err := ValidPassword(password); err != nil {
		return nil, err
	}
	dk, err := pbkdf2.Key(sha256.New, password, []byte(saltPrefix+roomID), Iterations, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(dk)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Key{gcm: gcm, aad: []byte(roomID)}, nil
}

// Seal encrypts plain with a fresh random IV: base64url(iv || ciphertext || tag), no padding.
func (k *Key) Seal(plain []byte) (string, error) {
	iv := make([]byte, ivLen)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	return k.sealWithIV(iv, plain), nil
}

func (k *Key) sealWithIV(iv, plain []byte) string {
	return base64.RawURLEncoding.EncodeToString(k.gcm.Seal(append([]byte(nil), iv...), iv, plain, k.aad))
}

// Open reverses Seal; it fails on a wrong key, altered data or a different room.
func (k *Key) Open(s string) ([]byte, error) {
	if len(s) > maxSealed {
		return nil, ErrBadPassword
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(raw) < ivLen+k.gcm.Overhead() {
		return nil, ErrBadPassword
	}
	plain, err := k.gcm.Open(nil, raw[:ivLen], raw[ivLen:], k.aad)
	if err != nil {
		return nil, ErrBadPassword
	}
	return plain, nil
}

// SealCam wraps a cam state for publishing: {"v":1,"e":"<sealed>"}. A nil key returns v unchanged.
func (k *Key) SealCam(v any) (any, error) {
	if k == nil {
		return v, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	s, err := k.Seal(b)
	if err != nil {
		return nil, err
	}
	return map[string]any{"v": 1, "e": s}, nil
}

// OpenState takes a peer's whole awareness state (JSON) and returns it with `cam` readable.
// States without a `cam` field pass through untouched. With a key, a plain or undecryptable `cam`
// is refused (ErrBadPassword); without one, a sealed `cam` is refused (ErrNeedPassword). The caller
// drops a refused state completely so it cannot change anything the hub knows.
func OpenState(k *Key, state json.RawMessage) (json.RawMessage, error) {
	var top map[string]json.RawMessage
	if json.Unmarshal(state, &top) != nil {
		return state, nil
	}
	camRaw, ok := top["cam"]
	if !ok {
		return state, nil
	}
	var env struct {
		E *string `json:"e"`
	}
	sealed := json.Unmarshal(camRaw, &env) == nil && env.E != nil
	switch {
	case k == nil && sealed:
		return nil, ErrNeedPassword
	case k == nil:
		return state, nil
	case !sealed:
		return nil, ErrBadPassword
	}
	plain, err := k.Open(*env.E)
	if err != nil || !json.Valid(plain) {
		return nil, ErrBadPassword
	}
	top["cam"] = plain
	out, err := json.Marshal(top)
	if err != nil {
		return nil, ErrBadPassword
	}
	return out, nil
}
