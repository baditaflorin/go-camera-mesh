// Package server is `camhub serve`: the camera page and a dashboard on one HTTPS origin, accounts,
// phones that connect over secure WebSockets, and the same event hub as `camhub up`.
// SERVER.md is the contract.
package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/net/netutil"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/push"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

// PagePath is where the camera page is served (its build has this base path).
const PagePath = "/mesh-camera-node/"

const (
	maxBody    = 64 << 10
	maxStreams = 50
)

// Config describes one server.
type Config struct {
	Domain    string // set: HTTPS with an automatic certificate on HTTPSAddr (and HTTP redirect on HTTPAddr)
	Email     string // optional contact address for the certificate authority
	HTTPAddr  string // default :80
	HTTPSAddr string // default :443
	Listen    string // plain HTTP on this address: for local testing (Domain empty) or behind a reverse proxy that does the HTTPS (Domain set)
	// AlertAfter: how long a camera that was watching may be quiet before camera_lost (default 1 minute).
	AlertAfter time.Duration
	// PushHosts are extra push services (host or host:port) notifications may be sent to.
	PushHosts []string
	// ActionsAllowPrivate lets rules call http and addresses that are not on the public internet (a
	// camhub at home talking to Home Assistant on the same network).
	ActionsAllowPrivate bool
	// TrustedProxies are the proxy addresses whose X-Forwarded-For is believed (behind-a-proxy mode only).
	TrustedProxies []netip.Prefix
	DataDir        string
	Version        string
	Log            *slog.Logger
	PageFS         fs.FS // the camera page build; default: the one built into the program
	DashFS         fs.FS // the dashboard; default: the one built into the program
	LogHistory     int   // events kept for /api/events (default 500)
}

// Server holds the state of a running service.
type Server struct {
	cfg     Config
	log     *slog.Logger
	Store   *store.Store
	Hub     *hub.Hub
	Bus     *hub.Bus
	audit   *Audit
	history *History
	watch   *watcher
	pushKey *push.Key
	// pushClient never follows a redirect: the address it posts to has been checked
	pushClient *http.Client
	actions    *http.Client // calls the addresses rules switch on
	engine     *engine
	stats      *stats
	photos     *photos
	composeMu  sync.Mutex
	pushSlots  chan struct{} // notifications being sent at once
	now        func() time.Time

	login    *failLimiter // wrong passwords and tokens, per address
	nameFail *failLimiter // wrong passwords, per account (a slower brake: it must not lock the owner out for long)
	devFail  *failLimiter // wrong phone keys, per address
	requests *rateLimiter // all /api requests, per address

	devMu       sync.Mutex
	devs        map[string]*devConn
	nextCli     atomic.Uint32
	pending     atomic.Int32 // sockets that have not said hello yet
	pendingMu   sync.Mutex
	pendingBy   map[string]int // ... per address
	streamCheck time.Duration  // how often a live feed re-checks its login (default 15 s)
	streamMu    sync.Mutex
	streamN     int
	streamBy    map[string]int
	pageHTML    []byte // index.html of the page with the server-mode marker
}

// New opens the data directory and builds the server (it does not listen).
func New(cfg Config) (*Server, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.PageFS == nil {
		cfg.PageFS = embeddedPage()
	}
	if cfg.DashFS == nil {
		cfg.DashFS = embeddedDashboard()
	}
	if cfg.AlertAfter <= 0 {
		cfg.AlertAfter = defaultAlertAfter
	}
	if cfg.LogHistory <= 0 {
		cfg.LogHistory = 500
	}
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, log: cfg.Log, Store: st, Hub: hub.New(), Bus: hub.NewBus(), now: time.Now, devs: map[string]*devConn{}, streamBy: map[string]int{}, pendingBy: map[string]int{}}
	s.streamCheck = 15 * time.Second
	s.watch = newWatcher()
	s.audit = OpenAudit(cfg.DataDir)
	s.history = OpenHistory(cfg.DataDir, cfg.LogHistory)
	raw, err := st.PushKey(push.GenerateKey)
	if err != nil {
		return nil, err
	}
	if s.pushKey, err = push.ParseKey(raw); err != nil {
		return nil, err
	}
	s.pushClient = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	s.actions, s.pushSlots = s.actionClient(), make(chan struct{}, 8)
	s.engine, s.stats, s.photos = newEngine(), openStats(cfg.DataDir), openPhotos(cfg.DataDir)
	s.login = newFailLimiter(s.clock)
	s.nameFail = newFailLimiter(s.clock)
	s.nameFail.free, s.nameFail.max = 10, 5*time.Minute
	s.devFail = newFailLimiter(s.clock)
	s.requests = newRateLimiter(s.clock, 20, 60)
	html, err := fs.ReadFile(cfg.PageFS, "index.html")
	if err != nil {
		return nil, fmt.Errorf("the camera page build has no index.html: %w", err)
	}
	s.pageHTML = markServerMode(html)
	// history follows the bus
	ch, _ := s.Bus.Subscribe()
	go func() {
		for e := range ch {
			s.history.Add(e)
		}
	}()
	alerts, _ := s.Bus.Subscribe()
	go s.deliverPushes(alerts)
	seen, _ := s.Bus.Subscribe()
	go s.follow(seen)
	s.recomposeAll() // what each phone should run, also after an upgrade
	return s, nil
}

func (s *Server) clock() time.Time { return s.now() }

// markServerMode tells the page it is served by camhub: it then talks to this server instead of the mesh.
func markServerMode(html []byte) []byte {
	const marker = `<meta name="camhub-server" content="1">`
	if i := bytes.Index(bytes.ToLower(html), []byte("<head>")); i >= 0 {
		i += len("<head>")
		return append(append(append([]byte{}, html[:i]...), marker...), html[i:]...)
	}
	return append([]byte(marker), html...)
}

// tls: people reach the service over HTTPS (ours, or a proxy's in front of us).
func (s *Server) tls() bool { return s.cfg.Domain != "" }

// proxied: a reverse proxy terminates HTTPS and talks plain HTTP to us.
func (s *Server) proxied() bool { return s.cfg.Domain != "" && s.cfg.Listen != "" }

// ip is the address of the person behind a request. Behind a trusted proxy that is the nearest
// X-Forwarded-For entry the proxy itself did not vouch for (so a client cannot choose its own address);
// otherwise it is the connection's address, and forwarding headers are ignored.
func (s *Server) ip(r *http.Request) string {
	direct := clientIP(r)
	if !s.proxied() || len(s.cfg.TrustedProxies) == 0 {
		return direct
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil || !s.trusted(a.Unmap()) {
		return direct
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		h, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			return direct // a malformed chain is not believed
		}
		h = h.Unmap()
		if s.trusted(h) {
			continue
		}
		fake := &http.Request{RemoteAddr: net.JoinHostPort(h.String(), "0")}
		return clientIP(fake)
	}
	return direct
}

func (s *Server) trusted(a netip.Addr) bool {
	for _, p := range s.cfg.TrustedProxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// baseURL is how a person reaches this server, for the links it makes.
func (s *Server) baseURL(r *http.Request) string {
	if s.tls() {
		return "https://" + s.cfg.Domain
	}
	return "http://" + r.Host
}

// Handler returns the whole HTTP surface.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.routes(mux)
	mux.Handle("GET /ws/device", http.HandlerFunc(s.wsDevice))
	mux.Handle(PagePath, s.pageHandler())
	mux.Handle("/", s.dashHandler())
	return s.secure(mux)
}

// clientIP is the address the connection came from. Proxy headers are never trusted.
//
// An IPv6 address counts as its /64: one subscriber normally holds a whole /64, so keying on the full
// address would give an attacker billions of fresh throttle keys.
func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		h = r.RemoteAddr
	}
	a, err := netip.ParseAddr(h)
	if err != nil {
		return h
	}
	a = a.Unmap()
	if a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.String()
		}
	}
	return a.String()
}

// secure wraps everything: right host, security headers, and a request rate limit on the API.
func (s *Server) secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.tls() {
			host := r.Host
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			if !strings.EqualFold(host, s.cfg.Domain) {
				http.Error(w, "unknown host", http.StatusMisdirectedRequest)
				return
			}
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=(), payment=(), usb=()")
		if s.tls() {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		h.Set("Content-Security-Policy", s.csp(strings.HasPrefix(r.URL.Path, PagePath)))
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
			if !s.requests.allow(s.ip(r)) {
				w.Header().Set("Retry-After", "1")
				writeErr(w, http.StatusTooManyRequests, "slow down")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// csp: everything from our own origin and nothing from anyone else. The camera page needs wasm for the
// detector and inline styles (its UI libraries inject <style>; scripts stay strict, and a style cannot send
// anything out because images, fonts and connections are limited to this site); the dashboard needs neither.
func (s *Server) csp(page bool) string {
	connect := "'self'"
	if s.tls() {
		connect += " wss://" + s.cfg.Domain
	}
	parts := []string{
		"default-src 'none'",
		"base-uri 'none'",
		"form-action 'self'",
		"frame-ancestors 'none'",
		"object-src 'none'",
		"connect-src " + connect,
		"img-src 'self' data: blob:",
		"font-src 'self'",
		"manifest-src 'self'",
	}
	if page {
		parts = append(parts,
			"script-src 'self' 'wasm-unsafe-eval'",
			"style-src 'self' 'unsafe-inline'", // two UI libraries in the page build inject <style> at run time and support no nonce
			"worker-src 'self' blob:",
			"media-src 'self' blob:",
		)
	} else {
		parts = append(parts, "script-src 'self'", "style-src 'self'", "media-src 'none'", "worker-src 'self'")
	}
	return strings.Join(parts, "; ")
}

// ---- small helpers ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// readJSON decodes a small JSON body, strictly.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second)) // a slow sender cannot hold the connection
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request body")
		return false
	}
	if dec.More() {
		writeErr(w, http.StatusBadRequest, "bad request body")
		return false
	}
	return true
}

// storeErr turns a store error into an honest status and a message without internal detail.
func storeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrExists):
		writeErr(w, http.StatusConflict, "that name is already taken")
	case errors.Is(err, store.ErrLimit):
		writeErr(w, http.StatusConflict, "limit reached")
	case errors.Is(err, store.ErrLastOwner):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrInvalid):
		msg := strings.TrimPrefix(err.Error(), "invalid: ")
		writeErr(w, http.StatusBadRequest, msg)
	default:
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

func originOK(r *http.Request, base string) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true // not a browser cross-site request
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	b, err := url.Parse(base)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, b.Scheme) && strings.EqualFold(u.Host, b.Host)
}

// ---- serving ----

// Run listens until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	handler := s.Handler()
	go s.runWatcher(ctx)
	var servers []*http.Server
	errc := make(chan error, 2)
	mk := func(addr string, h http.Handler) *http.Server {
		srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
			MaxHeaderBytes: 16 << 10, ErrorLog: slog.NewLogLogger(s.log.Handler(), slog.LevelDebug)}
		servers = append(servers, srv)
		return srv
	}
	switch {
	case s.proxied():
		srv := mk(s.cfg.Listen, handler)
		go func() { errc <- s.serve(srv, false) }()
		s.log.Info("serving behind a reverse proxy", "domain", s.cfg.Domain, "listen", s.cfg.Listen)
	case s.cfg.Domain != "":
		httpsAddr, httpAddr := orDefault(s.cfg.HTTPSAddr, ":443"), orDefault(s.cfg.HTTPAddr, ":80")
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(s.cfg.Domain),
			Cache:      autocert.DirCache(s.cfg.DataDir + "/autocert"),
			Email:      s.cfg.Email,
		}
		tc := m.TLSConfig()
		tc.MinVersion = tls.VersionTLS12
		https := mk(httpsAddr, handler)
		https.TLSConfig = tc
		redirect := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := r.Host
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			if !strings.EqualFold(host, s.cfg.Domain) {
				http.Error(w, "unknown host", http.StatusMisdirectedRequest)
				return
			}
			http.Redirect(w, r, "https://"+s.cfg.Domain+r.URL.RequestURI(), http.StatusMovedPermanently)
		})
		plain := mk(httpAddr, m.HTTPHandler(redirect))
		go func() { errc <- s.serve(https, true) }()
		go func() { errc <- s.serve(plain, false) }()
		s.log.Info("serving", "domain", s.cfg.Domain, "https", httpsAddr, "http", httpAddr)
	case s.cfg.Listen != "":
		srv := mk(s.cfg.Listen, handler)
		go func() { errc <- s.serve(srv, false) }()
		s.log.Info("serving plain HTTP (testing only)", "addr", s.cfg.Listen)
	default:
		return errors.New("give a domain, or an address to listen on for testing")
	}
	go func() { // expired sessions and invites do not wait for the next login to be forgotten
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.Store.Sweep()
			}
		}
	}()
	var err error
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(sctx)
		_ = srv.Close()
	}
	s.closeDevices()
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// serve listens on srv.Addr with a cap on open connections (so slow or idle clients cannot use up every file descriptor).
func (s *Server) serve(srv *http.Server, tlsOn bool) error {
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	ln = netutil.LimitListener(ln, 2000)
	if tlsOn {
		return srv.ServeTLS(ln, "", "")
	}
	return srv.Serve(ln)
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}
