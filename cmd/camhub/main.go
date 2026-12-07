// Command camhub is the Go side of the camera mesh: it mints join links for
// camera nodes (phones, tablets) and joins their mesh-common room as a peer to
// receive the events they report.
//
//	camhub invite -name kitchen -check person_presence        # new room + link + QR
//	camhub invite -room <id> -name porch -check motion
//	camhub watch  -room <id>                                  # NDJSON events on stdout
//
// See PROTOCOL.md for the wire format.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/baditaflorin/go-common/qrterm"
	"github.com/pion/webrtc/v4"

	"github.com/baditaflorin/go-camera-mesh/internal/api"
	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/mesh"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

// Defaults match mesh-common's createMeshConfig so Go and browsers meet in the same place.
const (
	defaultSignaling = "wss://turn.0docker.com/ws"
	defaultTurnToken = "https://turn.0docker.com/credentials"
	defaultPrefix    = "mesh-camera-node"
	defaultPage      = "https://baditaflorin.github.io/mesh-camera-node/"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "invite":
		err = cmdInvite(os.Args[2:])
	case "watch":
		err = cmdWatch(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "camhub:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  camhub invite [-room ID] -name NAME [-check SPEC]... [-page URL] [-qr=false]
  camhub watch  -room ID [-listen 127.0.0.1:8787] [-token T] [-webhook URL] [-only TYPE[:STATE]]...

A check SPEC is "person_presence", "motion", "person_count" or "object:label=cat",
with optional parameters: "person_presence:minConfidence=0.6,absentAfterMs=8000".
`)
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func cmdInvite(args []string) error {
	fs := flag.NewFlagSet("invite", flag.ExitOnError)
	room := fs.String("room", "", "room id; a new one is created when empty")
	name := fs.String("name", "", "device name, e.g. kitchen")
	page := fs.String("page", env("CAMHUB_PAGE", defaultPage), "camera node page URL")
	qr := fs.Bool("qr", true, "print a QR code")
	var checks multi
	fs.Var(&checks, "check", "check spec (repeatable)")
	_ = fs.Parse(args)

	id := *room
	if id == "" {
		var err error
		if id, err = protocol.NewRoomID(); err != nil {
			return err
		}
	}
	cs, err := api.ParseChecks(checks)
	if err != nil {
		return err
	}
	link, err := protocol.MakeLink(*page, id, *name, cs)
	if err != nil {
		return err
	}
	if *qr {
		art, err := qrterm.TextString(link)
		if err != nil {
			return err
		}
		fmt.Println(art)
	}
	fmt.Println("room:", id)
	fmt.Println("link:", link)
	if *room == "" {
		fmt.Println("\nnext: camhub watch -room", id)
	}
	return nil
}

func cmdWatch(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	room := fs.String("room", env("CAMHUB_ROOM", ""), "room id")
	prefix := fs.String("prefix", env("CAMHUB_PREFIX", defaultPrefix), "mesh-common storagePrefix of the camera node app")
	signaling := fs.String("signaling", env("CAMHUB_SIGNALING", defaultSignaling), "y-webrtc signaling URL (ws:// or wss://)")
	turn := fs.String("turn", env("CAMHUB_TURN", defaultTurnToken), "TURN credential URL; empty for STUN only")
	turnOrigin := fs.String("turn-origin", env("CAMHUB_TURN_ORIGIN", ""),
		"Origin header sent to the TURN credential URL, which only answers browser origins (default: the origin of -page)")
	relayOnly := fs.Bool("relay-only", os.Getenv("CAMHUB_RELAY_ONLY") == "1", "use only TURN relay candidates (to test the relay path; needs working TURN credentials)")
	page := fs.String("page", env("CAMHUB_PAGE", defaultPage), "camera node page URL (for /invite)")
	listen := fs.String("listen", "", "serve the local API on this address (e.g. 127.0.0.1:8787)")
	token := fs.String("token", env("CAMHUB_TOKEN", ""), "bearer token for the API (required off loopback)")
	webhook := fs.String("webhook", env("CAMHUB_WEBHOOK", ""), "POST every matching event as JSON to this URL")
	var only multi
	fs.Var(&only, "only", "webhook filter TYPE or TYPE:STATE, e.g. person_presence:present (repeatable)")
	verbose := fs.Bool("v", false, "debug logging")
	_ = fs.Parse(args)

	if !protocol.ValidRoomID(*room) {
		return errors.New("-room is required (the id printed by `camhub invite`)")
	}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	origin := *turnOrigin
	if origin == "" {
		origin = originOf(*page)
	} else if originOf(origin) != origin {
		return errors.New("-turn-origin must be an origin like https://example.org (scheme and host, no path)")
	}

	if *listen != "" && *token == "" && !isLoopback(*listen) {
		return errors.New("-token is required when -listen is not a loopback address")
	}
	var wh *webhookSink
	if *webhook != "" {
		var err error
		if wh, err = newWebhook(*webhook, only, log); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ice := iceServers(ctx, *turn, origin, log)
	if *relayOnly && len(ice) < 2 {
		return errors.New("-relay-only needs TURN servers, but none were loaded (see the turn credentials warning above)")
	}
	p, err := mesh.New(mesh.Config{
		SignalingURL: *signaling,
		Room:         protocol.RoomName(*prefix, *room),
		ICEServers:   ice,
		RelayOnly:    *relayOnly,
		Log:          log,
	})
	if err != nil {
		return err
	}

	h, bus := hub.New(), hub.NewBus()
	var stateMu sync.Mutex
	hs := protocol.HubState{V: protocol.Version, Role: "hub", Name: "hub", Assign: map[string][]protocol.Check{}}
	publish := func() error {
		return p.SetLocalState(map[string]any{"__peerId": p.PeerID(), "cam": hs})
	}
	if err := publish(); err != nil {
		return err
	}
	assign := func(in map[string][]protocol.Check) error {
		stateMu.Lock()
		defer stateMu.Unlock()
		next := map[string][]protocol.Check{}
		for k, v := range hs.Assign {
			next[k] = v
		}
		for k, v := range in {
			next[k] = v
		}
		prev := hs
		hs.Assign, hs.Rev = next, hs.Rev+1
		if err := publish(); err != nil {
			hs = prev
			return err
		}
		return nil
	}

	if *listen != "" {
		ln, err := net.Listen("tcp", *listen)
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: api.Handler(api.Hooks{Hub: h, Bus: bus, Room: *room, PageURL: *page, Assign: assign, Token: *token}),
			ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		go func() { <-ctx.Done(); _ = srv.Close() }()
		log.Info("api listening", "addr", ln.Addr().String())
	}

	// stdout: one JSON object per line
	out, cancelOut := bus.Subscribe()
	defer cancelOut()
	go func() {
		enc := json.NewEncoder(os.Stdout)
		for e := range out {
			_ = enc.Encode(e)
		}
	}()
	if wh != nil {
		wh.start(ctx, bus)
	}

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case ch := <-p.Changes():
				for _, e := range h.Handle(ch) {
					bus.Publish(e)
				}
			}
		}
	}()

	log.Info("joining room", "room", protocol.RoomName(*prefix, *room), "signaling", *signaling)
	p.Run(ctx)
	return nil
}

// iceServers returns the STUN servers plus, when the credential service answers, its TURN servers.
// The service only serves browser origins, so origin (when set) is sent as the Origin header.
func iceServers(ctx context.Context, turnURL, origin string, log *slog.Logger) []webrtc.ICEServer {
	servers := []webrtc.ICEServer{{URLs: []string{"stun:stun.l.google.com:19302", "stun:stun1.l.google.com:19302"}}}
	if turnURL == "" {
		return servers
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, turnURL, nil)
	if err != nil {
		log.Warn("turn credentials: bad URL, using STUN only", "err", err)
		return servers
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Warn("turn credentials unavailable, using STUN only", "err", err)
		return servers
	}
	defer res.Body.Close()
	var cred struct {
		Username string   `json:"username"`
		Password string   `json:"password"`
		URIs     []string `json:"uris"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&cred) != nil || len(cred.URIs) == 0 {
		log.Warn("turn credentials unusable, using STUN only (the service may reject this Origin; see -turn-origin)",
			"status", res.StatusCode, "origin", origin)
		return servers
	}
	log.Info("turn credentials loaded", "servers", len(cred.URIs))
	return append(servers, webrtc.ICEServer{URLs: cred.URIs, Username: cred.Username, Credential: cred.Password})
}

// originOf returns scheme://host[:port] of an http(s) URL, or "" if u is not one.
func originOf(u string) string {
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" || p.User != nil {
		return ""
	}
	return p.Scheme + "://" + p.Host
}

// webhookSink posts matching events to a URL, one at a time, in order.
type webhookSink struct {
	url    string
	only   []struct{ typ, state string }
	client *http.Client
	log    *slog.Logger
}

func newWebhook(url string, only []string, log *slog.Logger) (*webhookSink, error) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return nil, errors.New("-webhook must be an http(s) URL")
	}
	w := &webhookSink{url: url, client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // never follow a redirect with event data
	}}, log: log}
	for _, o := range only {
		typ, state, _ := strings.Cut(o, ":")
		if !protocol.ValidType(typ) {
			return nil, fmt.Errorf("-only %q: unknown type", o)
		}
		w.only = append(w.only, struct{ typ, state string }{typ, state})
	}
	return w, nil
}

func (w *webhookSink) matches(e hub.Envelope) bool {
	if e.Type != hub.TypeEvent {
		return e.Type == hub.TypeDeviceOnline || e.Type == hub.TypeDeviceOffline
	}
	if len(w.only) == 0 {
		return true
	}
	for _, o := range w.only {
		if e.Event.Type == o.typ && (o.state == "" || e.Event.State == o.state) {
			return true
		}
	}
	return false
}

func (w *webhookSink) start(ctx context.Context, bus *hub.Bus) {
	ch, cancel := bus.Subscribe()
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case e, ok := <-ch:
				if !ok {
					return
				}
				if w.matches(e) {
					w.post(ctx, e)
				}
			}
		}
	}()
}

func (w *webhookSink) post(ctx context.Context, e hub.Envelope) {
	body, _ := json.Marshal(e)
	for attempt := 1; attempt <= 3; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res, err := w.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
			res.Body.Close()
			if res.StatusCode < 300 {
				return
			}
			err = fmt.Errorf("status %d", res.StatusCode)
		}
		w.log.Warn("webhook failed", "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(attempt) * time.Second):
		}
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
