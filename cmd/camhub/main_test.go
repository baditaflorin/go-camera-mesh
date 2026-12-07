package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestOriginOf(t *testing.T) {
	cases := map[string]string{
		"https://baditaflorin.github.io/mesh-camera-node/?sim=1": "https://baditaflorin.github.io",
		"http://localhost:5173/app/":                             "http://localhost:5173",
		"https://example.org":                                    "https://example.org",
		"ftp://example.org/":                                     "",
		"not a url":                                              "",
		"https://user:pw@example.org/":                           "",
		"":                                                       "",
	}
	for in, want := range cases {
		if got := originOf(in); got != want {
			t.Errorf("originOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// credService mimics turn.0docker.com: JSON credentials for an allowed Origin, 403 otherwise.
func credService(allowed string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != allowed {
			http.Error(w, `{"error":"origin not allowed"}`, http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"username":"u","password":"p","ttl":3600,"uris":["turn:turn.example.org:3479"]}`))
	}))
}

func TestICEServersSendsOrigin(t *testing.T) {
	srv := credService("https://baditaflorin.github.io")
	defer srv.Close()

	got := iceServers(context.Background(), srv.URL, "https://baditaflorin.github.io", discard())
	if len(got) != 2 || got[1].Username != "u" || got[1].URLs[0] != "turn:turn.example.org:3479" {
		t.Fatalf("with allowed origin: %+v", got)
	}
	// wrong or missing Origin: STUN only, never a crash
	if got := iceServers(context.Background(), srv.URL, "https://evil.example", discard()); len(got) != 1 {
		t.Fatalf("wrong origin: %+v", got)
	}
	if got := iceServers(context.Background(), srv.URL, "", discard()); len(got) != 1 {
		t.Fatalf("no origin: %+v", got)
	}
	// empty URL disables the fetch
	if got := iceServers(context.Background(), "", "https://baditaflorin.github.io", discard()); len(got) != 1 {
		t.Fatalf("empty url: %+v", got)
	}
}
