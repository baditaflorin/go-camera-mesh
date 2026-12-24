// Package push sends Web Push messages: to one browser's subscription (RFC 8030), encrypted so that only
// that browser can read them (RFC 8291, aes128gcm) and signed with this server's VAPID key (RFC 8292).
// Standard library only.
package push

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Subscription is what a browser hands out: where to send, and the keys to encrypt for it.
type Subscription struct {
	Endpoint string
	P256dh   string // the browser's public key, base64url
	Auth     string // the browser's secret, base64url
}

// MaxPayload is the most plaintext one record may carry and still be accepted by every push service.
const MaxPayload = 3000

var b64 = base64.RawURLEncoding

func decode(s string) ([]byte, error) { return b64.DecodeString(strings.TrimRight(s, "=")) }

// Validate reports whether the keys of a subscription are usable.
func (s Subscription) Validate() error {
	_, _, err := s.keys()
	return err
}

func (s Subscription) keys() (*ecdh.PublicKey, []byte, error) {
	raw, err := decode(s.P256dh)
	if err != nil {
		return nil, nil, errors.New("bad p256dh key")
	}
	pub, err := ecdh.P256().NewPublicKey(raw)
	if err != nil {
		return nil, nil, errors.New("bad p256dh key")
	}
	auth, err := decode(s.Auth)
	if err != nil || len(auth) != 16 {
		return nil, nil, errors.New("bad auth secret")
	}
	return pub, auth, nil
}

// Key is the server's VAPID key pair. Browsers subscribe to its public half.
type Key struct {
	priv   *ecdsa.PrivateKey
	public string
}

// GenerateKey returns a new private key in the form ParseKey reads.
func GenerateKey() (string, error) {
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	return b64.EncodeToString(k.Bytes()), nil
}

// ParseKey reads a key made by GenerateKey.
func ParseKey(s string) (*Key, error) {
	raw, err := decode(s)
	if err != nil {
		return nil, fmt.Errorf("push key: %w", err)
	}
	priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return nil, fmt.Errorf("push key: %w", err)
	}
	pub, err := priv.PublicKey.Bytes()
	if err != nil {
		return nil, fmt.Errorf("push key: %w", err)
	}
	return &Key{priv: priv, public: b64.EncodeToString(pub)}, nil
}

// Public is the applicationServerKey a browser subscribes with.
func (k *Key) Public() string { return k.public }

// authorization is the VAPID header: a short-lived token saying who sends, for this push service only.
func (k *Key) authorization(endpoint, subject string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(12 * time.Hour).Unix(), "sub": subject})
	if err != nil {
		return "", err
	}
	signed := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	hash := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, k.priv, hash[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return "vapid t=" + signed + "." + b64.EncodeToString(sig) + ", k=" + k.public, nil
}

// Encrypt turns plaintext into the aes128gcm body only this subscription can open.
func Encrypt(sub Subscription, plaintext []byte) ([]byte, error) {
	ephemeral, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return encrypt(sub, ephemeral, salt, plaintext)
}

func encrypt(sub Subscription, ephemeral *ecdh.PrivateKey, salt, plaintext []byte) ([]byte, error) {
	if len(plaintext) > MaxPayload {
		return nil, errors.New("message too long")
	}
	ua, auth, err := sub.keys()
	if err != nil {
		return nil, err
	}
	shared, err := ephemeral.ECDH(ua)
	if err != nil {
		return nil, err
	}
	as := ephemeral.PublicKey().Bytes()
	derive := func(secret, salt []byte, info string, n int) []byte {
		prk, err1 := hkdf.Extract(sha256.New, secret, salt)
		out, err2 := hkdf.Expand(sha256.New, prk, info, n)
		err = errors.Join(err, err1, err2)
		return out
	}
	ikm := derive(shared, auth, "WebPush: info\x00"+string(ua.Bytes())+string(as), 32)
	cek := derive(ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce := derive(ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// header: salt, record size, length of the sender's key, the key; then one record ending in 0x02 (the last)
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, 4096)
	out = append(append(out, byte(len(as))), as...)
	return gcm.Seal(out, nonce, append(append([]byte{}, plaintext...), 2), nil), nil
}

// Message is one notification to deliver.
type Message struct {
	Payload []byte
	TTL     time.Duration // how long the push service keeps it for a phone that is off
	Topic   string        // a newer message with the same topic replaces an undelivered one (max 32 URL-safe characters)
	Subject string        // who to contact about this sender: an https: or mailto: address
}

// ErrGone means the subscription no longer exists and should be forgotten.
var ErrGone = errors.New("the subscription is gone")

// Send posts the message to the subscription's push service.
func Send(ctx context.Context, client *http.Client, key *Key, sub Subscription, m Message) error {
	body, err := Encrypt(sub, m.Payload)
	if err != nil {
		return err
	}
	auth, err := key.authorization(sub.Endpoint, m.Subject, time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(m.TTL.Seconds())))
	req.Header.Set("Urgency", "high")
	if m.Topic != "" {
		req.Header.Set("Topic", m.Topic)
	}
	res, err := client.Do(req)
	if err != nil {
		// the address is a secret of the subscriber: keep it out of logs
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("push service unreachable: %w", ue.Err)
		}
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
		return ErrGone
	case res.StatusCode < 200 || res.StatusCode > 299:
		return fmt.Errorf("the push service refused it (%d)", res.StatusCode)
	}
	return nil
}
