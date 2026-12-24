package server

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

func browserKeys(t *testing.T) map[string]string {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	return map[string]string{"p256dh": base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), "auth": base64.RawURLEncoding.EncodeToString(auth)}
}

func TestPushEndpoints(t *testing.T) {
	s := &Server{cfg: Config{PushHosts: []string{"127.0.0.1:9", "push.internal.example"}}}
	for endpoint, want := range map[string]bool{
		"https://fcm.googleapis.com/fcm/send/abc":                true,
		"https://updates.push.services.mozilla.com/wpush/v2/abc": true,
		"https://web.push.apple.com/abc":                         true,
		"https://db5p.notify.windows.com/w/?token=abc":           true,
		"http://127.0.0.1:9/push/abc":                            true,
		"https://push.internal.example/abc":                      true,
		"http://push.internal.example/abc":                       false, // plain HTTP only to this machine
		"http://127.0.0.1:10/push/abc":                           false,
		"http://fcm.googleapis.com/abc":                          false,
		"https://fcm.googleapis.com:8443/abc":                    false,
		"https://fcm.googleapis.com.evil.example/abc":            false,
		"https://user@fcm.googleapis.com/abc":                    false,
		"https://evil.example/fcm.googleapis.com":                false,
		"https://169.254.169.254/latest":                         false,
		"https://10.10.10.10/":                                   false,
		"file:///etc/passwd":                                     false,
		"":                                                       false,
	} {
		if got := s.pushEndpointOK(endpoint); got != want {
			t.Errorf("%q: %v, want %v", endpoint, got, want)
		}
	}
}

func TestNotifications(t *testing.T) {
	var mu sync.Mutex
	var got []*http.Request
	status := http.StatusCreated
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r)
		w.WriteHeader(status)
	}))
	defer service.Close()
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(got) }

	e := newEnv(t)
	e.s.cfg.PushHosts = []string{strings.TrimPrefix(service.URL, "http://")}
	owner := e.owner()
	viewer := e.viewer(owner)
	sub := func(who *http.Cookie, endpoint string) int {
		return e.do("POST", "/api/push/subscribe", map[string]any{"endpoint": endpoint, "keys": browserKeys(t)}, who, nil).code
	}
	if code := e.do("GET", "/api/push", nil, nil, nil).code; code != http.StatusUnauthorized {
		t.Fatalf("key without login: %d", code)
	}
	if code := sub(owner, "https://evil.example/x"); code != http.StatusBadRequest {
		t.Fatalf("an address of choice was accepted: %d", code)
	}
	mine, theirs := service.URL+"/push/owner", service.URL+"/push/viewer"
	if a, b := sub(owner, mine), sub(viewer, theirs); a != 200 || b != 200 {
		t.Fatalf("subscribe: %d %d", a, b)
	}

	// an alert goes to everyone who asked; other envelopes to nobody
	e.s.Bus.Publish(hub.Envelope{Type: hub.TypeDeviceOffline, Device: "kitchen"})
	e.s.Bus.Publish(hub.Envelope{Type: hub.TypeCameraLost, Device: "kitchen", Detail: "the phone is offline"})
	eventually(t, "both browsers are told", func() bool { return count() == 2 })

	// a test goes to one's own browser only
	if code := e.do("POST", "/api/push/test", map[string]any{"endpoint": theirs}, owner, nil).code; code != http.StatusNotFound {
		t.Fatalf("test to someone else's browser: %d", code)
	}
	if code := e.do("POST", "/api/push/test", map[string]any{"endpoint": mine}, owner, nil).code; code != 200 {
		t.Fatalf("test: %d", code)
	}
	// nobody can turn off someone else's
	e.do("POST", "/api/push/unsubscribe", map[string]any{"endpoint": mine}, viewer, nil)
	if n := len(e.s.Store.Pushes()); n != 2 {
		t.Fatalf("subscriptions: %d", n)
	}

	// the push service says the browser is gone: forget it
	mu.Lock()
	status = http.StatusGone
	mu.Unlock()
	if code := e.do("POST", "/api/push/test", map[string]any{"endpoint": mine}, owner, nil).code; code != http.StatusBadGateway {
		t.Fatalf("test of a gone browser: %d", code)
	}
	if n := len(e.s.Store.Pushes()); n != 1 {
		t.Fatalf("gone subscription kept: %d", n)
	}

	// removing a person stops their notifications
	for _, u := range e.s.Store.Users() {
		if u.Role == store.Viewer {
			if err := e.s.Store.DeleteUser(u.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := len(e.s.Store.Pushes()); n != 0 {
		t.Fatalf("a removed person still gets notifications: %d", n)
	}
}

func TestPushKeyIsKept(t *testing.T) {
	dir := t.TempDir()
	a, err := New(Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(Config{DataDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if a.pushKey.Public() != b.pushKey.Public() {
		t.Fatal("a restart made a new key: every browser would have to subscribe again")
	}
}
