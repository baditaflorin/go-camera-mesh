package push

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The worked example of RFC 8291 (section 5 and appendix A).
const (
	rfcAuth   = "BTBZMqHH6r4Tts7J_aSIgg"
	rfcUA     = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfcASPriv = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	rfcSalt   = "DGv6ra1nlYgDCS1FRnbzlw"
	rfcText   = "When I grow up, I want to be a watermelon"
	rfcBody   = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
)

func TestEncryptMatchesRFC8291(t *testing.T) {
	priv, _ := decode(rfcASPriv)
	as, err := ecdh.P256().NewPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	salt, _ := decode(rfcSalt)
	out, err := encrypt(Subscription{P256dh: rfcUA, Auth: rfcAuth}, as, salt, []byte(rfcText))
	if err != nil {
		t.Fatal(err)
	}
	if got := b64.EncodeToString(out); got != rfcBody {
		t.Fatalf("got  %s\nwant %s", got, rfcBody)
	}
}

func TestSend(t *testing.T) {
	raw, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	status := http.StatusCreated
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(status)
	}))
	defer srv.Close()
	sub := Subscription{Endpoint: srv.URL + "/push/secret-id", P256dh: rfcUA, Auth: rfcAuth}
	m := Message{Payload: []byte("hi"), TTL: time.Hour, Topic: "abc", Subject: "mailto:a@b.example"}
	send := func() error { return Send(context.Background(), srv.Client(), key, sub, m) }
	if err := send(); err != nil {
		t.Fatal(err)
	}
	for h, want := range map[string]string{"Content-Encoding": "aes128gcm", "Ttl": "3600", "Topic": "abc", "Urgency": "high"} {
		if got.Header.Get(h) != want {
			t.Errorf("%s = %q, want %q", h, got.Header.Get(h), want)
		}
	}
	// the token is signed by the key it names, for this service only
	auth := strings.TrimPrefix(got.Header.Get("Authorization"), "vapid t=")
	tok, k, _ := strings.Cut(auth, ", k=")
	if k != key.Public() {
		t.Fatalf("k = %q", k)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q", tok)
	}
	pubRaw, _ := decode(k)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pubRaw)
	if err != nil {
		t.Fatal(err)
	}
	sig, _ := decode(parts[2])
	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(sig) != 64 || !ecdsa.Verify(pub, hash[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("bad signature")
	}
	var claims struct {
		Aud, Sub string
		Exp      int64
	}
	body, _ := decode(parts[1])
	if err := json.Unmarshal(body, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Aud != srv.URL || claims.Sub != m.Subject || claims.Exp < time.Now().Unix() || claims.Exp > time.Now().Add(24*time.Hour).Unix() {
		t.Fatalf("claims %+v", claims)
	}

	status = http.StatusGone
	if err := send(); !errors.Is(err, ErrGone) {
		t.Fatalf("gone: %v", err)
	}
	status = http.StatusForbidden
	if err := send(); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("refused: %v", err)
	}
	srv.Close()
	if err := send(); err == nil || strings.Contains(err.Error(), "secret-id") {
		t.Fatalf("unreachable error must not carry the address: %v", err)
	}
}

func TestBadKeys(t *testing.T) {
	for _, s := range []Subscription{{}, {P256dh: "abc", Auth: rfcAuth}, {P256dh: rfcUA, Auth: "short"}} {
		if s.Validate() == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}
