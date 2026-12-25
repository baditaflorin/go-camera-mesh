// Command camhub is the Go side of the camera mesh: it mints join links for
// camera nodes (phones, tablets) and joins their mesh-common room as a peer to
// receive the events they report.
//
//	camhub up                                  # QR code for your phone, then readable events
//	camhub invite -name porch -check motion    # another device, same room
//	camhub watch                               # JSON lines on stdout, for scripts
//
// See PROTOCOL.md for the wire format.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	"strconv"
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
	"github.com/baditaflorin/go-camera-mesh/internal/secure"
)

// Defaults match mesh-common's createMeshConfig so Go and browsers meet in the same place.
const (
	defaultSignaling = "wss://turn.0docker.com/ws"
	defaultTurnToken = "https://turn.0docker.com/credentials"
	defaultPrefix    = "mesh-camera-node"
	defaultPage      = "https://baditaflorin.github.io/mesh-camera-node/"
)

// version is set at build time (-ldflags "-X main.version=v0.1.0").
var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "up":
		err = runWatch(os.Args[2:], true)
	case "invite":
		err = cmdInvite(os.Args[2:])
	case "watch":
		err = runWatch(os.Args[2:], false)
	case "serve":
		err = runServe(os.Args[2:])
	case "version", "-version", "--version":
		fmt.Println("camhub", version)
		return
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
	fmt.Fprint(os.Stderr, `camhub - receive camera events from phones and tablets

  camhub up                  start here: shows a QR code for your phone, then prints what it sees
  camhub invite -name NAME   a join link + QR for another device (same room)
  camhub watch               join the room and print events as JSON lines (for scripts)
  camhub serve -domain D     run as a web service at your own domain (accounts, dashboard, HTTPS): see SERVER.md
  camhub version

Common options (up/invite):  -name NAME  -check SPEC (repeatable)  -sim  -new
  A check SPEC is "person_presence" (default), "motion", "person_count", "object:label=cat",
  "lights", "zone:name=door,x=0.6,y=0.2,w=0.3,h=0.7" (a rectangle, as fractions of the frame),
  or "line:name=door,x1=0.5,y1=0,x2=0.5,y2=1" (counts people crossing it in and out),
  with optional parameters: "person_presence:minConfidence=0.6,absentAfterMs=8000".
  Zones and lines are easier to draw on the phone's preview than to type.
  -sim uses a simulated camera (no real camera needed); -new starts a new room.
More (watch/up): -listen 127.0.0.1:8787 -token T  -webhook URL  -exec 'COMMAND'  -only TYPE[:STATE]  -v

The room is remembered between runs, so links you already scanned keep working.
`)
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// pageWithSim adds ?sim=1 (the simulated camera) to a page URL.
func pageWithSim(page string) string {
	if strings.Contains(page, "?") {
		return page + "&sim=1"
	}
	return page + "?sim=1"
}

// inviteLink builds the join link for one device.
func inviteLink(page, roomID, name, password string, checkSpecs []string, sim bool) (string, error) {
	// With no checks the link carries only the room and name (a short link makes a small,
	// easy-to-scan QR code); the camera page then runs its default, person presence.
	cs, err := api.ParseChecks(checkSpecs)
	if err != nil {
		return "", err
	}
	if sim {
		page = pageWithSim(page)
	}
	return protocol.MakeLink(page, roomID, name, password, cs)
}

func printInvite(w io.Writer, link string, qr bool) error {
	if qr {
		art, err := qrterm.TextString(link)
		if err != nil {
			return err
		}
		fmt.Fprintln(w, art)
	}
	fmt.Fprintln(w, link)
	return nil
}

func cmdInvite(args []string) error {
	fs := flag.NewFlagSet("invite", flag.ExitOnError)
	room := fs.String("room", "", "room id (default: the saved room, created if there is none)")
	fresh := fs.Bool("new", false, "start a new room instead of reusing the saved one")
	name := fs.String("name", "phone", "device name, e.g. kitchen")
	page := fs.String("page", env("CAMHUB_PAGE", defaultPage), "camera node page URL")
	sim := fs.Bool("sim", false, "use a simulated camera (no real camera needed)")
	qr := fs.Bool("qr", true, "print a QR code")
	password := fs.String("password", env("CAMHUB_PASSWORD", ""), "room password (optional, 8 to 64 characters); goes into the link")
	var checks multi
	fs.Var(&checks, "check", "check spec (repeatable; default: the page watches for people)")
	_ = fs.Parse(args)

	id, created, err := resolveRoom(*room, *fresh)
	if err != nil {
		return err
	}
	link, err := inviteLink(*page, id, *name, *password, checks, *sim)
	if err != nil {
		return err
	}
	if err := printInvite(os.Stdout, link, *qr); err != nil {
		return err
	}
	fmt.Println("room:", id)
	if created {
		fmt.Println("(a new room was created and saved)")
	}
	fmt.Println("\nnext: camhub up")
	return nil
}

// runWatch joins the room and prints events. With up set it is the beginner path: it
// reuses or creates the saved room, shows the invite for a phone, and prints readable lines.
func runWatch(args []string, up bool) error {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	room := fs.String("room", env("CAMHUB_ROOM", ""), "room id (default: the saved room)")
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
	execCmd := fs.String("exec", env("CAMHUB_EXEC", ""), "run this shell command for every matching event (details in CAMHUB_* variables and JSON on stdin)")
	execTimeout := fs.Duration("exec-timeout", 30*time.Second, "stop an -exec command that runs longer than this")
	var only multi
	fs.Var(&only, "only", "filter for -webhook and -exec: TYPE or TYPE:STATE, e.g. person_presence:present (repeatable)")
	password := fs.String("password", env("CAMHUB_PASSWORD", ""),
		"room password (optional, 8 to 64 characters): everything on the mesh is encrypted with it and links carry it; prefer CAMHUB_PASSWORD so it stays out of the process list")
	verbose := fs.Bool("v", false, "debug logging")
	pretty := fs.Bool("pretty", up, "print readable lines instead of JSON")
	// extras for `up`
	name := fs.String("name", "phone", "up: name of the first device")
	sim := fs.Bool("sim", false, "up: simulated camera, no real camera needed")
	fresh := fs.Bool("new", false, "up: start a new room instead of reusing the saved one")
	qr := fs.Bool("qr", true, "up: print a QR code")
	var checks multi
	fs.Var(&checks, "check", "up: check spec (repeatable; default: the page watches for people)")
	_ = fs.Parse(args)

	roomID := *room
	var created bool
	var err error
	switch {
	case up:
		if roomID, created, err = resolveRoom(*room, *fresh); err != nil {
			return err
		}
	case roomID == "":
		if roomID = loadRoom(); roomID == "" {
			return errors.New("no room yet: run `camhub up` (or `camhub invite`) first, or pass -room")
		}
	case !protocol.ValidRoomID(roomID):
		return errors.New("-room is not a valid room id")
	}

	level := slog.LevelInfo
	switch {
	case *verbose:
		level = slog.LevelDebug
	case *pretty:
		level = slog.LevelWarn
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
		if wh, err = newWebhook(*webhook, only, log); err != nil {
			return err
		}
	}
	var key *secure.Key
	if *password != "" {
		if key, err = secure.Derive(*password, roomID); err != nil {
			return fmt.Errorf("-password: %w", err)
		}
	}
	var ex *execSink
	if *execCmd != "" {
		if ex, err = newExecSink(*execCmd, *execTimeout, only, log); err != nil {
			return err
		}
	}
	if up {
		link, err := inviteLink(*page, roomID, *name, *password, checks, *sim)
		if err != nil {
			return err
		}
		if created {
			fmt.Fprintln(os.Stderr, "Created a new room (saved, so links keep working next time).")
		}
		fmt.Fprintf(os.Stderr, "\nOn your phone: scan this QR code with the camera app, or open the link below.\n\n")
		if err := printInvite(os.Stderr, link, *qr); err != nil {
			return err
		}
		if key != nil {
			fmt.Fprintf(os.Stderr, "\nPassword protected: only this link (it contains the password) or a link from `camhub invite` with the same password can join.\n")
		}
		fmt.Fprintf(os.Stderr, "\nThen tap \"Start camera\" on the page and allow the camera.\n")
		fmt.Fprintf(os.Stderr, "Another device:  camhub invite -name tablet        Stop: Ctrl-C\n\nWaiting for devices...\n\n")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ice := iceServers(ctx, *turn, origin, log)
	if *relayOnly && len(ice) < 2 {
		return errors.New("-relay-only needs TURN servers, but none were loaded (see the turn credentials warning above)")
	}
	p, err := mesh.New(mesh.Config{
		SignalingURL: *signaling,
		Room:         protocol.RoomName(*prefix, roomID),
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
		cam, err := key.SealCam(hs)
		if err != nil {
			return err
		}
		return p.SetLocalState(map[string]any{"__peerId": p.PeerID(), "cam": cam})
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
		srv := &http.Server{Handler: api.Handler(api.Hooks{Hub: h, Bus: bus, Room: roomID, PageURL: *page, Assign: assign, Token: *token, Password: *password}),
			ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		go func() { <-ctx.Done(); _ = srv.Close() }()
		log.Info("api listening", "addr", ln.Addr().String())
	}

	// stdout: readable lines, or one JSON object per line
	out, cancelOut := bus.Subscribe()
	defer cancelOut()
	go func() {
		enc := json.NewEncoder(os.Stdout)
		for e := range out {
			if *pretty {
				if line := formatEnvelope(e); line != "" {
					fmt.Println(line)
				}
				continue
			}
			_ = enc.Encode(e)
		}
	}()
	if wh != nil {
		wh.start(ctx, bus)
	}
	if ex != nil {
		ex.start(ctx, bus)
	}

	go func() {
		warned := map[uint32]bool{} // peers already reported as unreadable
		for {
			select {
			case <-ctx.Done():
				return
			case ch := <-p.Changes():
				if !ch.Removed && len(ch.State) > 0 {
					st, err := secure.OpenState(key, ch.State)
					if err != nil {
						// Dropped completely: an unreadable or unsigned state must not change anything.
						if !warned[ch.ClientID] {
							warned[ch.ClientID] = true
							warnUnreadable(log, ch.ClientID, err)
						}
						continue
					}
					ch.State = st
				}
				for _, e := range h.Handle(ch) {
					bus.Publish(e)
				}
			}
		}
	}()

	log.Info("joining room", "room", protocol.RoomName(*prefix, roomID), "signaling", *signaling)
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
	filter eventFilter
	client *http.Client
	log    *slog.Logger
	secret string // when set, every post is signed (see sign)
}

// sign returns the headers that let the receiver check a post came from this camhub:
// X-CamHub-Timestamp (unix seconds) and X-CamHub-Signature: sha256=HMAC-SHA256(secret, timestamp + "." + body).
func sign(secret string, ts int64, body []byte) (stamp, sig string) {
	stamp = strconv.FormatInt(ts, 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(stamp + "."))
	m.Write(body)
	return stamp, "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func newWebhook(url string, only []string, log *slog.Logger) (*webhookSink, error) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return nil, errors.New("-webhook must be an http(s) URL")
	}
	f, err := newEventFilter(only)
	if err != nil {
		return nil, err
	}
	return &webhookSink{url: url, filter: f, log: log, client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // never follow a redirect with event data
	}}}, nil
}

// matches: camera events pass the -only filter; online/offline, lost/back and low-battery notices always pass.
func (w *webhookSink) matches(e hub.Envelope) bool {
	if e.Type == hub.TypeEvent {
		return w.filter.matchEvent(e)
	}
	switch e.Type {
	case hub.TypeDeviceOnline, hub.TypeDeviceOffline, hub.TypeCameraLost, hub.TypeCameraBack, hub.TypeBatteryLow, hub.TypeAlert, hub.TypeActionFailed:
		return true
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
	var dbuf [12]byte
	_, _ = rand.Read(dbuf[:])
	delivery := hex.EncodeToString(dbuf[:])
	for attempt := 1; attempt <= 3; attempt++ {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CamHub-Delivery", delivery) // the same for every retry of one event, so receivers can de-duplicate
		if w.secret != "" {
			stamp, sig := sign(w.secret, time.Now().Unix(), body)
			req.Header.Set("X-CamHub-Timestamp", stamp)
			req.Header.Set("X-CamHub-Signature", sig)
		}
		res, err := w.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
			res.Body.Close()
			if res.StatusCode < 300 {
				return
			}
			err = fmt.Errorf("status %d", res.StatusCode)
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the URL may carry a secret (a webhook id): log what went wrong, not where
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

// warnUnreadable explains, once per peer, why its data is being ignored.
func warnUnreadable(log *slog.Logger, clientID uint32, err error) {
	switch {
	case errors.Is(err, secure.ErrNeedPassword):
		log.Warn("a peer uses a room password but camhub has none: start it with -password (or CAMHUB_PASSWORD)", "client", clientID)
	default:
		log.Warn("ignoring a peer whose data does not match the room password (wrong password, or an old link made without it)", "client", clientID)
	}
}
