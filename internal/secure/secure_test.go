package secure

import (
	"encoding/json"
	"strings"
	"testing"
)

const room = "0123456789abcdef0123456789abcdef"

func key(t *testing.T, pw, r string) *Key {
	t.Helper()
	k, err := Derive(pw, r)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestRoundTripAndTamper(t *testing.T) {
	k := key(t, "correct horse", room)
	s, err := k.Seal([]byte(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := k.Open(s)
	if err != nil || string(got) != `{"a":1}` {
		t.Fatalf("got %q, %v", got, err)
	}
	s2, _ := k.Seal([]byte(`{"a":1}`))
	if s == s2 {
		t.Fatal("two seals of the same text are equal: the IV is not random")
	}
	for name, c := range map[string]*Key{
		"wrong password": key(t, "wrong horse!", room),
		"other room":     key(t, "correct horse", "ffffffffffffffffffffffffffffffff"),
	} {
		if _, err := c.Open(s); err != ErrBadPassword {
			t.Errorf("%s opened: %v", name, err)
		}
	}
	flipped := []byte(s)
	flipped[len(flipped)/2] ^= 1
	if _, err := k.Open(string(flipped)); err == nil {
		t.Error("altered data opened")
	}
	for _, bad := range []string{"", "!!!", "AAAA", strings.Repeat("A", maxSealed+1)} {
		if _, err := k.Open(bad); err != ErrBadPassword {
			t.Errorf("Open(%.10q) = %v", bad, err)
		}
	}
}

func TestValidPassword(t *testing.T) {
	for p, ok := range map[string]bool{
		"short": false, "eightchr": true, strings.Repeat("x", 64): true, strings.Repeat("x", 65): false,
		"tab\tinside!": false, "pässwörd ok": true,
	} {
		if err := ValidPassword(p); (err == nil) != ok {
			t.Errorf("%q: %v", p, err)
		}
	}
	if _, err := Derive("short", room); err == nil {
		t.Error("Derive accepted a short password")
	}
}

// The page (WebCrypto) must open what Go seals and the other way round. These vectors pin
// both directions; mesh-camera-node tests/secure.test.ts holds the same two strings.
const (
	vecPassword = "correct horse battery"
	vecPlain    = `{"v":1,"role":"camera","name":"phone"}`
	// made here with the IV 00 01 .. 0b
	vecGo = "AAECAwQFBgcICQoLy3noB8Np0sN4m6vOsYSrduGGswGxQmhESTOv1G3UdZkojRjGTDOBKLmhRhCZ3DPHUhyR84-t"
	// made by WebCrypto (the page algorithm) with the IV c8 c9 .. d3
	vecPage = "yMnKy8zNzs_Q0dLTEEg6NcNzp9vFpLieV9z6BJzVTgF5OaVslT56oacfQDQ4LczvJ5ih-G4lxZfPhD-DId6DHQPB"
)

func TestVectors(t *testing.T) {
	k := key(t, vecPassword, room)
	iv := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	if got := k.sealWithIV(iv, []byte(vecPlain)); got != vecGo {
		t.Fatalf("Go vector changed:\n%s", got)
	}
	if p, err := k.Open(vecGo); err != nil || string(p) != vecPlain {
		t.Fatalf("Go vector: %q %v", p, err)
	}
	if p, err := k.Open(vecPage); err != nil || string(p) != vecPlain {
		t.Fatalf("page vector: %q %v", p, err)
	}
}

func state(cam string) json.RawMessage {
	return json.RawMessage(`{"__peerId":"x","cam":` + cam + `}`)
}

func TestOpenState(t *testing.T) {
	k := key(t, "correct horse", room)
	sealed, _ := k.SealCam(map[string]any{"v": 1, "role": "camera", "name": "kitchen"})
	sb, _ := json.Marshal(sealed)

	out, err := OpenState(k, state(string(sb)))
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Cam struct{ Name string } `json:"cam"`
	}
	if json.Unmarshal(out, &back) != nil || back.Cam.Name != "kitchen" {
		t.Fatalf("opened state %s", out)
	}

	plain := state(`{"v":1,"role":"camera","name":"evil"}`)
	if _, err := OpenState(k, plain); err != ErrBadPassword {
		t.Errorf("plain cam with a key: %v", err)
	}
	if _, err := OpenState(key(t, "another one!", room), state(string(sb))); err != ErrBadPassword {
		t.Errorf("wrong password: %v", err)
	}
	if _, err := OpenState(nil, state(string(sb))); err != ErrNeedPassword {
		t.Errorf("sealed without a key: %v", err)
	}
	if got, err := OpenState(nil, plain); err != nil || string(got) != string(plain) {
		t.Errorf("no password mode must be unchanged: %s %v", got, err)
	}
	// states with no cam, and junk, pass through for the hub to ignore
	for _, s := range []string{`{"name":"somebody"}`, `null`, `[]`, `7`} {
		if got, err := OpenState(k, json.RawMessage(s)); err != nil || string(got) != s {
			t.Errorf("%s: %s %v", s, got, err)
		}
	}
	// a sealed cam whose plaintext is not JSON is refused
	bad, _ := k.Seal([]byte("not json"))
	if _, err := OpenState(k, state(`{"v":1,"e":"`+bad+`"}`)); err != ErrBadPassword {
		t.Errorf("non-JSON plaintext: %v", err)
	}
}

func TestSealCamNilKeyIsIdentity(t *testing.T) {
	var k *Key
	v := map[string]any{"a": 1}
	got, err := k.SealCam(v)
	if err != nil || got.(map[string]any)["a"] != 1 {
		t.Fatalf("%v %v", got, err)
	}
}
