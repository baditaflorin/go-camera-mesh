package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"

	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

const pw = "correct horse battery staple"

type env struct {
	t   *testing.T
	s   *Server
	ts  *httptest.Server
	dir string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	page := fstest.MapFS{
		"index.html":            {Data: []byte("<!doctype html><html><head><title>p</title></head><body>page</body></html>")},
		"assets/app-abc.js":     {Data: []byte("console.log(1)")},
		"assets/app-abc.js.map": {Data: []byte("{}")},
		"mediapipe/wasm/x.wasm": {Data: []byte("\x00asm")},
		"secret-dir/inner.txt":  {Data: []byte("inner")},
	}
	dir := t.TempDir()
	s, err := New(Config{Listen: "127.0.0.1:0", DataDir: dir, Version: "test", PageFS: page})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { s.closeDevices(); ts.Close() })
	return &env{t: t, s: s, ts: ts, dir: dir}
}

type resp struct {
	code int
	body []byte
	h    http.Header
	c    []*http.Cookie
}

func (r resp) json(v any) {
	if err := json.Unmarshal(r.body, v); err != nil {
		panic(string(r.body))
	}
}

func (e *env) do(method, path string, body any, cookie *http.Cookie, hdr map[string]string) resp {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.ts.URL+path, rd)
	if method != "GET" {
		req.Header.Set("X-CamHub", "1")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	res, err := e.ts.Client().Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{res.StatusCode, b, res.Header, res.Cookies()}
}

// owner makes the first owner and returns a logged-in cookie.
func (e *env) owner() *http.Cookie {
	e.t.Helper()
	tok, _, _ := e.s.Store.NewInvite(store.KindSetup, "", "", nil, "")
	r := e.do("POST", "/api/setup", map[string]string{"token": tok, "name": "owner1", "password": pw}, nil, nil)
	if r.code != 200 || len(r.c) == 0 {
		e.t.Fatalf("setup: %d %s", r.code, r.body)
	}
	return r.c[0]
}

func (e *env) viewer(owner *http.Cookie) *http.Cookie {
	e.t.Helper()
	var inv struct{ Link string }
	e.do("POST", "/api/user-invites", map[string]string{"role": "viewer"}, owner, nil).json(&inv)
	tok := inv.Link[strings.Index(inv.Link, "#")+1:]
	r := e.do("POST", "/api/join", map[string]string{"token": tok, "name": "viewer1", "password": pw}, nil, nil)
	if r.code != 200 {
		e.t.Fatalf("join: %d %s", r.code, r.body)
	}
	return r.c[0]
}

// phone enrolls a phone and returns its id and secret.
func (e *env) phone(owner *http.Cookie, name string) (id, secret string) {
	e.t.Helper()
	var inv struct{ Link string }
	r := e.do("POST", "/api/device-invites", map[string]any{"name": name}, owner, nil)
	if r.code != 200 {
		e.t.Fatalf("invite: %d %s", r.code, r.body)
	}
	r.json(&inv)
	if !strings.Contains(inv.Link, PagePath+"#enroll=") {
		e.t.Fatalf("link %q", inv.Link)
	}
	tok := inv.Link[strings.Index(inv.Link, "=")+1:]
	var d struct{ ID, Secret, Name string }
	r = e.do("POST", "/api/enroll", map[string]string{"token": tok}, nil, nil)
	if r.code != 200 {
		e.t.Fatalf("enroll: %d %s", r.code, r.body)
	}
	r.json(&d)
	return d.ID, d.Secret
}

func (e *env) dial(origin string) *websocket.Conn {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	opts := &websocket.DialOptions{}
	if origin != "" {
		opts.HTTPHeader = http.Header{"Origin": {origin}}
	}
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.ts.URL, "http")+"/ws/device", opts)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func wsSend(t *testing.T, c *websocket.Conn, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

func wsRead(c *websocket.Conn) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, b, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m, nil
}

func (e *env) connect(id, secret string) (*websocket.Conn, map[string]any) {
	e.t.Helper()
	c := e.dial("")
	wsSend(e.t, c, map[string]any{"t": "hello", "v": 1, "id": id, "secret": secret})
	m, err := wsRead(c)
	if err != nil || m["t"] != "ok" {
		e.t.Fatalf("hello: %v %v", m, err)
	}
	return c, m
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if f() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// ---- tests ----

func TestHeadersAndStatic(t *testing.T) {
	e := newEnv(t)
	r := e.do("GET", PagePath, nil, nil, nil)
	if r.code != 200 || !strings.Contains(string(r.body), `<meta name="camhub-server" content="1">`) {
		t.Fatalf("page: %d %s", r.code, r.body)
	}
	csp := r.h.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "wasm-unsafe-eval", "frame-ancestors 'none'", "connect-src 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("page CSP lacks %q: %s", want, csp)
		}
	}
	if strings.Contains(csp, "http") || strings.Contains(csp, "*") {
		t.Errorf("page CSP names another origin: %s", csp)
	}
	d := e.do("GET", "/", nil, nil, nil)
	dcsp := d.h.Get("Content-Security-Policy")
	if d.code != 200 || strings.Contains(dcsp, "wasm-unsafe-eval") || strings.Contains(dcsp, "unsafe-inline") {
		t.Errorf("dashboard CSP too loose: %d %s", d.code, dcsp)
	}
	for _, h := range []string{"X-Content-Type-Options", "Referrer-Policy", "X-Frame-Options", "Permissions-Policy"} {
		if r.h.Get(h) == "" || d.h.Get(h) == "" {
			t.Errorf("missing header %s", h)
		}
	}
	if a := e.do("GET", PagePath+"assets/app-abc.js", nil, nil, nil); a.code != 200 || !strings.Contains(a.h.Get("Cache-Control"), "immutable") {
		t.Errorf("asset: %d %v", a.code, a.h)
	}
	for _, p := range []string{PagePath + "assets/app-abc.js.map", PagePath + "assets/", PagePath + "secret-dir/", PagePath + "../x", PagePath + "nope", "/nope", "/api/nope", "/app.js/../x"} {
		if c := e.do("GET", p, nil, nil, nil).code; c != 404 && c != 301 {
			t.Errorf("%s -> %d, want 404", p, c)
		}
	}
	if c := e.do("POST", PagePath, map[string]string{}, nil, nil).code; c != 405 {
		t.Errorf("POST page -> %d", c)
	}
	if c := e.do("GET", "/api/hello", nil, nil, nil).h.Get("Cache-Control"); c != "no-store" {
		t.Errorf("api cache-control %q", c)
	}
}

func TestSetupOnceAndCSRF(t *testing.T) {
	e := newEnv(t)
	var h struct{ Setup bool }
	e.do("GET", "/api/hello", nil, nil, nil).json(&h)
	if !h.Setup {
		t.Error("fresh server should offer setup")
	}
	tok, _, _ := e.s.Store.NewInvite(store.KindSetup, "", "", nil, "")
	body := map[string]string{"token": tok, "name": "owner1", "password": pw}
	if c := e.do("POST", "/api/setup", body, nil, map[string]string{"X-CamHub": ""}).code; c != 403 {
		t.Errorf("without X-CamHub: %d", c)
	}
	if c := e.do("POST", "/api/setup", body, nil, map[string]string{"Origin": "https://evil.example"}).code; c != 403 {
		t.Errorf("foreign Origin: %d", c)
	}
	if c := e.do("POST", "/api/setup", map[string]string{"token": tok, "name": "owner1", "password": "short"}, nil, nil).code; c != 400 {
		t.Errorf("short password: %d", c)
	}
	r := e.do("POST", "/api/setup", body, nil, map[string]string{"Origin": e.ts.URL})
	if r.code != 200 {
		t.Fatalf("setup: %d %s", r.code, r.body)
	}
	ck := r.c[0]
	if !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" {
		t.Errorf("cookie flags: %+v", ck)
	}
	var me struct{ Name, Role string }
	e.do("GET", "/api/me", nil, ck, nil).json(&me)
	if me.Name != "owner1" || me.Role != "owner" {
		t.Errorf("me: %+v", me)
	}
	if c := e.do("POST", "/api/setup", body, nil, nil).code; c != 403 {
		t.Errorf("setup token reused: %d", c)
	}
	tok2, _, _ := e.s.Store.NewInvite(store.KindSetup, "", "", nil, "")
	if c := e.do("POST", "/api/setup", map[string]string{"token": tok2, "name": "second1", "password": pw}, nil, nil).code; c != 403 {
		t.Errorf("setup after the first account: %d", c)
	}
	if c := e.do("POST", "/api/setup", map[string]any{"token": "x", "name": "a", "password": "b", "extra": 1}, nil, nil).code; c != 400 {
		t.Errorf("unknown field: %d", c)
	}
}

func TestLoginThrottleAndLogout(t *testing.T) {
	e := newEnv(t)
	e.owner()
	bad := map[string]string{"name": "owner1", "password": "not the password!!"}
	var codes []int
	for i := 0; i < 7; i++ {
		codes = append(codes, e.do("POST", "/api/login", bad, nil, nil).code)
	}
	if codes[0] != 401 || codes[4] != 401 || codes[6] != 429 {
		t.Errorf("codes %v: want 401s then 429", codes)
	}
	// the right password is refused while throttled (guessing must not learn anything)
	if c := e.do("POST", "/api/login", map[string]string{"name": "owner1", "password": pw}, nil, nil).code; c != 429 {
		t.Errorf("throttled login with right password: %d", c)
	}
	r := e.do("POST", "/api/login", bad, nil, nil)
	if r.h.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	// same message for unknown user and wrong password
	e2 := newEnv(t)
	e2.owner()
	a := e2.do("POST", "/api/login", map[string]string{"name": "owner1", "password": "wrong password 123"}, nil, nil)
	b := e2.do("POST", "/api/login", map[string]string{"name": "nobody1", "password": "wrong password 123"}, nil, nil)
	if a.code != b.code || string(a.body) != string(b.body) {
		t.Errorf("login tells users apart: %s vs %s", a.body, b.body)
	}
	good := e2.do("POST", "/api/login", map[string]string{"name": "OWNER1", "password": pw}, nil, nil)
	if good.code != 200 {
		t.Fatalf("login: %d", good.code)
	}
	ck := good.c[0]
	if c := e2.do("POST", "/api/logout", nil, ck, nil).code; c != 200 {
		t.Errorf("logout: %d", c)
	}
	if c := e2.do("GET", "/api/me", nil, ck, nil).code; c != 401 {
		t.Errorf("session after logout: %d", c)
	}
}

func TestRolesAndTokens(t *testing.T) {
	e := newEnv(t)
	own := e.owner()
	view := e.viewer(own)
	e.phone(own, "porch")

	if c := e.do("GET", "/api/devices", nil, nil, nil).code; c != 401 {
		t.Errorf("devices without login: %d", c)
	}
	if c := e.do("GET", "/api/devices", nil, view, nil).code; c != 200 {
		t.Errorf("viewer reads devices: %d", c)
	}
	for _, p := range []struct{ m, path string }{
		{"GET", "/api/users"}, {"GET", "/api/tokens"}, {"GET", "/api/audit"},
		{"POST", "/api/device-invites"}, {"POST", "/api/user-invites"}, {"POST", "/api/tokens"}, {"POST", "/api/qr"},
		{"DELETE", "/api/devices/x"}, {"PUT", "/api/devices/x/checks"}, {"PATCH", "/api/users/x"}, {"DELETE", "/api/users/x"},
	} {
		if c := e.do(p.m, p.path, map[string]string{}, view, nil).code; c != 403 {
			t.Errorf("viewer %s %s -> %d, want 403", p.m, p.path, c)
		}
	}
	var made struct{ Token string }
	e.do("POST", "/api/tokens", map[string]string{"name": "ha"}, own, nil).json(&made)
	tk := map[string]string{"Authorization": "Bearer " + made.Token}
	if c := e.do("GET", "/api/devices", nil, nil, tk).code; c != 200 {
		t.Errorf("token reads devices: %d", c)
	}
	if c := e.do("GET", "/api/events", nil, nil, tk).code; c != 200 {
		t.Errorf("token reads events: %d", c)
	}
	for _, p := range []string{"/api/users", "/api/tokens", "/api/audit"} {
		if c := e.do("GET", p, nil, nil, tk).code; c != 401 {
			t.Errorf("token reads %s: %d, want 401", p, c)
		}
	}
	if c := e.do("POST", "/api/device-invites", map[string]string{"name": "x"}, nil, tk).code; c != 401 {
		t.Errorf("token creates an invite: %d", c)
	}
	if c := e.do("GET", "/api/devices", nil, nil, map[string]string{"Authorization": "Bearer cht_wrong"}).code; c != 401 {
		t.Errorf("wrong token: %d", c)
	}
	// disabling a person ends their session at once; the last owner cannot be removed
	var users struct{ Users []struct{ ID, Name string } }
	e.do("GET", "/api/users", nil, own, nil).json(&users)
	var vid, oid string
	for _, u := range users.Users {
		if u.Name == "viewer1" {
			vid = u.ID
		} else {
			oid = u.ID
		}
	}
	if c := e.do("PATCH", "/api/users/"+vid, map[string]bool{"disabled": true}, own, nil).code; c != 200 {
		t.Fatalf("disable: %d", c)
	}
	if c := e.do("GET", "/api/devices", nil, view, nil).code; c != 401 {
		t.Errorf("disabled viewer still reads: %d", c)
	}
	if c := e.do("DELETE", "/api/users/"+oid, nil, own, nil).code; c != 409 {
		t.Errorf("delete last owner: %d", c)
	}
	var au struct{ Audit []AuditRecord }
	e.do("GET", "/api/audit", nil, own, nil).json(&au)
	var seen []string
	for _, a := range au.Audit {
		seen = append(seen, a.Action)
	}
	for _, want := range []string{"account_created", "device_enrolled", "user_disabled", "token_created"} {
		if !strings.Contains(strings.Join(seen, ","), want) {
			t.Errorf("audit lacks %s: %v", want, seen)
		}
	}
}

func TestPhoneLifecycle(t *testing.T) {
	e := newEnv(t)
	own := e.owner()
	id, secret := e.phone(own, "porch")

	// an invite is single-use and enrollment gives the phone a key the server never stores
	raw, _ := readFile(e.dir + "/state.json")
	if strings.Contains(raw, secret) {
		t.Error("state.json holds the phone secret in clear")
	}

	c, ok := e.connect(id, secret)
	defer c.CloseNow()
	if ok["name"] != "porch" || ok["rev"].(float64) != 1 {
		t.Errorf("ok frame: %v", ok)
	}
	// the phone claims to be somebody else; the server uses the registered name
	wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{
		"v": 1, "role": "hub", "name": "evil", "status": "running", "caps": []string{"person_presence"},
		"checks": []map[string]any{{"id": "presence", "type": "person_presence"}}, "state": map[string]any{"presence": map[string]any{"present": true, "count": 1}},
		"seq": 1, "events": []map[string]any{{"id": "a-1", "t": 1000, "check": "presence", "type": "person_presence", "state": "present"}},
	}})
	var devs struct{ Devices []deviceView }
	eventually(t, "device online", func() bool {
		e.do("GET", "/api/devices", nil, own, nil).json(&devs)
		return len(devs.Devices) == 1 && devs.Devices[0].Online
	})
	if devs.Devices[0].Name != "porch" || devs.Devices[0].Status != "running" {
		t.Errorf("device view: %+v", devs.Devices[0])
	}
	// a second state with a new event: delivered once
	wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{
		"v": 1, "role": "camera", "name": "porch", "status": "running", "seq": 2,
		"events": []map[string]any{{"id": "a-1", "t": 1000, "check": "presence", "type": "person_presence", "state": "present"}, {"id": "a-2", "t": 2000, "check": "presence", "type": "person_presence", "state": "absent"}},
	}})
	var ev struct {
		Events []struct {
			Type, Device string
			Event        *struct{ ID, State string }
		}
	}
	eventually(t, "event in history", func() bool {
		e.do("GET", "/api/events", nil, own, nil).json(&ev)
		n := 0
		for _, x := range ev.Events {
			if x.Type == "event" {
				n++
			}
		}
		return n == 1
	})
	for _, x := range ev.Events {
		if x.Type == "event" && (x.Event.ID != "a-2" || x.Device != "porch") {
			t.Errorf("event: %+v", x)
		}
	}

	// the owner changes the checks: the connected phone is told
	if r := e.do("PUT", "/api/devices/"+id+"/checks", map[string]any{"checks": []map[string]any{{"id": "m", "type": "motion"}}}, own, nil); r.code != 200 {
		t.Fatalf("set checks: %d %s", r.code, r.body)
	}
	m, err := wsRead(c)
	if err != nil || m["t"] != "assign" || m["rev"].(float64) <= ok["rev"].(float64) {
		t.Errorf("assign frame: %v %v", m, err)
	}
	if r := e.do("PUT", "/api/devices/"+id+"/checks", map[string]any{"checks": []map[string]any{{"id": "m", "type": "telepathy"}}}, own, nil); r.code != 400 {
		t.Errorf("bad checks: %d", r.code)
	}

	// revoking tells the phone, closes the socket and the key stops working; offline is announced
	if r := e.do("DELETE", "/api/devices/"+id, nil, own, nil); r.code != 200 {
		t.Fatalf("revoke: %d", r.code)
	}
	m, _ = wsRead(c)
	if m["t"] != "revoked" {
		t.Errorf("revoked frame: %v", m)
	}
	_, err = wsRead(c)
	if websocket.CloseStatus(err) != closeBadAuth {
		t.Errorf("close after revoke: %v", err)
	}
	c2 := e.dial("")
	defer c2.CloseNow()
	wsSend(t, c2, map[string]any{"t": "hello", "v": 1, "id": id, "secret": secret})
	if _, err := wsRead(c2); websocket.CloseStatus(err) != closeBadAuth {
		t.Errorf("revoked key accepted: %v", err)
	}
	eventually(t, "device offline in history", func() bool {
		e.do("GET", "/api/events", nil, own, nil).json(&ev)
		for _, x := range ev.Events {
			if x.Type == "device_offline" {
				return true
			}
		}
		return false
	})
}

func TestSocketRefusals(t *testing.T) {
	e := newEnv(t)
	own := e.owner()
	id, secret := e.phone(own, "porch")

	// wrong secret
	c := e.dial("")
	wsSend(t, c, map[string]any{"t": "hello", "v": 1, "id": id, "secret": "nope"})
	if _, err := wsRead(c); websocket.CloseStatus(err) != closeBadAuth {
		t.Errorf("wrong secret: %v", err)
	}
	// not a hello
	c = e.dial("")
	wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{}})
	if _, err := wsRead(c); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Errorf("no hello: %v", err)
	}
	// a web page of another site cannot open the socket
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.ts.URL, "http")+"/ws/device", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://evil.example"}}})
	if err == nil || res == nil || res.StatusCode != 403 {
		t.Errorf("foreign origin: %v %v", err, res)
	}
	// same origin is fine
	u, _ := url.Parse(e.ts.URL)
	ok := e.dial("http://" + u.Host)
	ok.CloseNow()

	// a second connection of the same phone replaces the first
	a, _ := e.connect(id, secret)
	defer a.CloseNow()
	b, _ := e.connect(id, secret)
	defer b.CloseNow()
	if _, err := wsRead(a); websocket.CloseStatus(err) != closeReplace {
		t.Errorf("replaced: %v", err)
	}
	// a flood of states does not stop the phone, and a broken frame closes it
	for i := 0; i < 100; i++ {
		wsSend(t, b, map[string]any{"t": "state", "cam": map[string]any{"v": 1, "status": "running", "seq": i}})
	}
	wsSend(t, b, map[string]any{"t": "ping"})
	b.Write(context.Background(), websocket.MessageText, []byte("{broken"))
	if _, err := wsRead(b); websocket.CloseStatus(err) != websocket.StatusUnsupportedData {
		t.Errorf("broken frame: %v", err)
	}
	// repeated bad keys from one address get throttled
	var last int
	wsURL := "ws" + strings.TrimPrefix(e.ts.URL, "http") + "/ws/device"
	for i := 0; i < 8; i++ {
		ctx2, c2 := context.WithTimeout(context.Background(), 2*time.Second)
		cc, r2, err := websocket.Dial(ctx2, wsURL, nil)
		if err == nil {
			wsSend(t, cc, map[string]any{"t": "hello", "v": 1, "id": id, "secret": "bad"})
			wsRead(cc)
			cc.CloseNow()
		} else if r2 != nil {
			last = r2.StatusCode
		}
		c2()
	}
	if last != 429 {
		t.Errorf("no throttle on bad phone keys: last status %d", last)
	}
}

func TestEnrollRefusals(t *testing.T) {
	e := newEnv(t)
	own := e.owner()
	var inv struct{ Link string }
	e.do("POST", "/api/device-invites", map[string]any{"name": "porch"}, own, nil).json(&inv)
	tok := inv.Link[strings.Index(inv.Link, "=")+1:]
	if r := e.do("POST", "/api/enroll", map[string]string{"token": tok}, nil, nil); r.code != 200 {
		t.Fatalf("first enroll: %d", r.code)
	}
	if r := e.do("POST", "/api/enroll", map[string]string{"token": tok}, nil, nil); r.code != 403 {
		t.Errorf("token reused: %d", r.code)
	}
	if r := e.do("POST", "/api/device-invites", map[string]any{"name": "bad<name>"}, own, nil); r.code != 400 {
		t.Errorf("bad name: %d", r.code)
	}
	if r := e.do("POST", "/api/qr", map[string]string{"text": "https://evil.example/x"}, own, nil); r.code != 400 {
		t.Errorf("qr of foreign link: %d", r.code)
	}
	if r := e.do("POST", "/api/qr", map[string]string{"text": inv.Link}, own, nil); r.code != 200 || r.h.Get("Content-Type") != "image/png" {
		t.Errorf("qr: %d %s", r.code, r.h.Get("Content-Type"))
	}
}

func TestForceIdentity(t *testing.T) {
	b, ok := forceIdentity(json.RawMessage(`{"role":"hub","name":"evil","v":9,"status":"running"}`), "porch")
	if !ok {
		t.Fatal("refused")
	}
	var m struct {
		Cam struct {
			Role, Name, Status string
			V                  int
		}
	}
	_ = json.Unmarshal(b, &m)
	if m.Cam.Role != "camera" || m.Cam.Name != "porch" || m.Cam.V != 1 || m.Cam.Status != "running" {
		t.Errorf("%+v", m)
	}
	for _, bad := range []string{`null`, `[]`, `"x"`, `{`, ``} {
		if _, ok := forceIdentity(json.RawMessage(bad), "p"); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestHostCheck(t *testing.T) {
	s, err := New(Config{Domain: "cams.example.org", DataDir: t.TempDir(), PageFS: fstest.MapFS{"index.html": {Data: []byte("<head></head>")}}})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	for host, want := range map[string]int{"cams.example.org": 200, "CAMS.example.org:443": 200, "evil.example": 421, "127.0.0.1": 421} {
		req := httptest.NewRequest("GET", "/api/hello", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Host %s -> %d, want %d", host, rec.Code, want)
		}
		if want == 200 && rec.Header().Get("Strict-Transport-Security") == "" {
			t.Error("no HSTS over HTTPS")
		}
	}
	// the cookie over HTTPS is __Host- prefixed and Secure
	tok, _, _ := s.Store.NewInvite(store.KindSetup, "", "", nil, "")
	b, _ := json.Marshal(map[string]string{"token": tok, "name": "owner1", "password": pw})
	req := httptest.NewRequest("POST", "/api/setup", bytes.NewReader(b))
	req.Host = "cams.example.org"
	req.Header.Set("X-CamHub", "1")
	req.Header.Set("Origin", "https://cams.example.org")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	cs := rec.Result().Cookies()
	if rec.Code != 200 || len(cs) != 1 || cs[0].Name != "__Host-camhub" || !cs[0].Secure {
		t.Errorf("https cookie: %d %+v", rec.Code, cs)
	}
}

func readFile(p string) (string, error) {
	b, err := os.ReadFile(p)
	return string(b), err
}

func TestParallelLoginBurstIsCounted(t *testing.T) {
	e := newEnv(t)
	e.owner()
	var mu sync.Mutex
	counts := map[int]int{}
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := e.do("POST", "/api/login", map[string]string{"name": "owner1", "password": "wrong password 123"}, nil, nil).code
			mu.Lock()
			counts[c]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if counts[401] > 6 || counts[429] < 30 {
		t.Errorf("a burst of 40 got %v: only the first few may reach the password check", counts)
	}
}

func TestClientIPv6IsItsSlash64(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.9:5000":                   "203.0.113.9",
		"[2001:db8:1:2:aaaa:bbbb:cccc:1]:80": "2001:db8:1:2::/64",
		"[2001:db8:1:2:1:2:3:4]:80":          "2001:db8:1:2::/64",
		"[2001:db8:1:3::1]:80":               "2001:db8:1:3::/64",
		"[::ffff:198.51.100.7]:80":           "198.51.100.7",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = in
		if got := clientIP(r); got != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
}

func TestLimiterTableIsBounded(t *testing.T) {
	now := time.Now()
	l := newFailLimiter(func() time.Time { return now })
	for i := 0; i < tableCap+2000; i++ {
		l.fail(fmt.Sprintf("k%d", i))
	}
	if len(l.m) > tableCap {
		t.Errorf("table grew to %d", len(l.m))
	}
	// take / refund: a charge given back leaves no trace
	l2 := newFailLimiter(func() time.Time { return now })
	if _, ok := l2.take("x"); !ok {
		t.Fatal("first take refused")
	}
	l2.refund("x")
	if len(l2.m) != 0 {
		t.Error("refund left an entry")
	}
	for i := 0; i < 5; i++ {
		l2.take("y")
	}
	if _, ok := l2.take("y"); ok {
		t.Error("sixth take allowed")
	}
	now = now.Add(5 * time.Second)
	if _, ok := l2.take("y"); !ok {
		t.Error("still blocked after the wait")
	}
}

func TestStreamEndsWhenLoginEnds(t *testing.T) {
	e := newEnv(t)
	e.s.streamCheck = 100 * time.Millisecond
	own := e.owner()
	view := e.viewer(own)
	open := func(ck *http.Cookie) (*http.Response, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, "GET", e.ts.URL+"/api/stream", nil)
		req.AddCookie(ck)
		res, err := e.ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res, cancel
	}
	res, cancel := open(view)
	defer cancel()
	if res.StatusCode != 200 {
		t.Fatalf("stream: %d", res.StatusCode)
	}
	var users struct{ Users []struct{ ID, Name string } }
	e.do("GET", "/api/users", nil, own, nil).json(&users)
	for _, u := range users.Users {
		if u.Name == "viewer1" {
			e.do("PATCH", "/api/users/"+u.ID, map[string]bool{"disabled": true}, own, nil)
		}
	}
	done := make(chan struct{})
	go func() { io.Copy(io.Discard, res.Body); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the live feed kept flowing after the viewer was disabled")
	}
	// at most maxStreamsPer open feeds per login
	var held []context.CancelFunc
	defer func() {
		for _, c := range held {
			c()
		}
	}()
	for i := 0; i < maxStreamsPer; i++ {
		r, c := open(own)
		held = append(held, c)
		if r.StatusCode != 200 {
			t.Fatalf("stream %d: %d", i, r.StatusCode)
		}
	}
	r, c := open(own)
	defer c()
	if r.StatusCode != 503 {
		t.Errorf("stream over the per-login cap: %d", r.StatusCode)
	}
}

func TestReplacedConnectionIsNotReportedOffline(t *testing.T) {
	e := newEnv(t)
	own := e.owner()
	id, secret := e.phone(own, "porch")
	state := map[string]any{"t": "state", "cam": map[string]any{"v": 1, "status": "running", "seq": 1}}
	a, _ := e.connect(id, secret)
	wsSend(t, a, state)
	eventually(t, "online", func() bool { return len(e.s.Hub.Devices()) == 1 })
	b, _ := e.connect(id, secret)
	defer b.CloseNow()
	wsSend(t, b, state)
	wsRead(a) // closed: replaced
	time.Sleep(300 * time.Millisecond)
	for _, ev := range e.s.history.Recent(100) {
		if ev.Type == "device_offline" {
			t.Errorf("a phone that reconnected was reported offline: %+v", ev)
		}
	}
	if n := len(e.s.Hub.Devices()); n != 1 {
		t.Errorf("%d devices online, want 1", n)
	}
}

func TestEventFloodFromOnePhoneIsCapped(t *testing.T) {
	e := newEnv(t)
	own := e.owner()
	id, secret := e.phone(own, "porch")
	c, _ := e.connect(id, secret)
	defer c.CloseNow()
	n := 0
	for frame := 0; frame < 15; frame++ {
		var evs []map[string]any
		for i := 0; i < 30; i++ {
			n++
			evs = append(evs, map[string]any{"id": fmt.Sprintf("f-%d", n), "t": n, "check": "presence", "type": "person_presence", "state": "present"})
		}
		wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{"v": 1, "status": "running", "seq": frame, "events": evs}})
		time.Sleep(210 * time.Millisecond) // stay inside the frame rate limit
	}
	time.Sleep(300 * time.Millisecond)
	got := 0
	for _, ev := range e.s.history.Recent(500) {
		if ev.Type == "event" {
			got++
		}
	}
	if got == 0 || got > 130 {
		t.Errorf("%d events recorded from a flood of ~420 (the first frame is only seen, never replayed)", got)
	}
}

func TestPendingSocketsPerAddressAreCapped(t *testing.T) {
	e := newEnv(t)
	var conns []*websocket.Conn
	defer func() {
		for _, c := range conns {
			c.CloseNow()
		}
	}()
	refused := 0
	for i := 0; i < maxPendingIP+3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		c, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.ts.URL, "http")+"/ws/device", nil)
		cancel()
		if err != nil {
			if res != nil && (res.StatusCode == 503 || res.StatusCode == 429) {
				refused++
			}
			continue
		}
		conns = append(conns, c) // silent: never says hello
	}
	if len(conns) > maxPendingIP || refused < 3 {
		t.Errorf("%d silent sockets held, %d refused (cap %d)", len(conns), refused, maxPendingIP)
	}
}

func TestClientAddressBehindProxy(t *testing.T) {
	mk := func(trusted string) *Server {
		cfg := Config{Domain: "cams.example.org", Listen: "127.0.0.1:0", DataDir: t.TempDir(), PageFS: fstest.MapFS{"index.html": {Data: []byte("<head></head>")}}}
		for _, p := range strings.Split(trusted, ",") {
			if p != "" {
				cfg.TrustedProxies = append(cfg.TrustedProxies, netip.MustParsePrefix(p))
			}
		}
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	req := func(remote string, xff ...string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return r
	}
	s := mk("127.0.0.1/32")
	for name, c := range map[string]struct {
		r    *http.Request
		want string
	}{
		"the proxy vouches for the client":                 {req("127.0.0.1:5", "203.0.113.9"), "203.0.113.9"},
		"a client cannot prepend its own address":          {req("127.0.0.1:5", "6.6.6.6, 203.0.113.9"), "203.0.113.9"},
		"a client of an untrusted address is not believed": {req("198.51.100.4:5", "6.6.6.6"), "198.51.100.4"},
		"no header: the proxy itself":                      {req("127.0.0.1:5"), "127.0.0.1"},
		"a garbled chain is not believed":                  {req("127.0.0.1:5", "not-an-ip"), "127.0.0.1"},
		"ipv6 clients count as their /64":                  {req("127.0.0.1:5", "2001:db8:1:2:3:4:5:6"), "2001:db8:1:2::/64"},
		"a trusted hop in the chain is skipped":            {req("127.0.0.1:5", "203.0.113.9, 127.0.0.1"), "203.0.113.9"},
	} {
		if got := s.ip(c.r); got != c.want {
			t.Errorf("%s: got %s, want %s", name, got, c.want)
		}
	}
	// no trusted proxies configured: forwarding headers are never believed
	s2 := mk("")
	if got := s2.ip(req("127.0.0.1:5", "203.0.113.9")); got != "127.0.0.1" {
		t.Errorf("untrusted setup believed a header: %s", got)
	}
	// plain-HTTP testing mode (no domain): headers ignored even if a proxy list were given
	s3, _ := New(Config{Listen: "127.0.0.1:0", DataDir: t.TempDir(), PageFS: fstest.MapFS{"index.html": {Data: []byte("<head></head>")}}, TrustedProxies: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
	if got := s3.ip(req("127.0.0.1:5", "203.0.113.9")); got != "127.0.0.1" {
		t.Errorf("test mode believed a header: %s", got)
	}
	if !s.proxied() || !s.tls() {
		t.Error("proxy mode should count as HTTPS to the people")
	}
}

// A new server has nothing to list; the dashboard calls .slice() and .map() on these, so null breaks a view.
func TestFreshServerListsAreNeverNull(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	for path, key := range map[string]string{"/api/events": "events", "/api/devices": "devices", "/api/tokens": "tokens", "/api/users": "users", "/api/audit": "audit"} {
		r := e.do("GET", path, nil, owner, nil)
		var got map[string]any
		r.json(&got)
		if _, ok := got[key].([]any); r.code != 200 || !ok {
			t.Errorf("%s: %d %s: %q must be a list", path, r.code, r.body, key)
		}
	}
}

func TestDashboardDeepLinks(t *testing.T) {
	e := newEnv(t)
	js, err := fs.ReadFile(e.s.cfg.DashFS, "app.js")
	if err != nil {
		t.Fatal(err)
	}
	if len(dashViews) == 0 {
		t.Fatal("no views")
	}
	for path := range dashViews {
		if r := e.do("GET", path, nil, nil, nil); r.code != 200 || !strings.Contains(string(r.body), "app.js") {
			t.Errorf("%s: %d %s", path, r.code, r.body)
		}
		if !strings.Contains(string(js), `path: "`+path+`"`) {
			t.Errorf("app.js has no view at %s", path)
		}
	}
	if n := strings.Count(string(js), `path: "/`); n != len(dashViews) {
		t.Errorf("app.js has %d views, the server serves %d", n, len(dashViews))
	}
	// each camera has its own address, and there is one for adding a camera
	for _, path := range []string{"/cameras/add", "/cameras/aB3_-x"} {
		if r := e.do("GET", path, nil, nil, nil); r.code != 200 || !strings.Contains(string(r.body), "app.js") {
			t.Errorf("%s: %d %s", path, r.code, r.body)
		}
	}
	for _, path := range []string{"/nope", "/events/x", "/cameras/a/b", "/cameras/x.js", "/api"} {
		if r := e.do("GET", path, nil, nil, nil); r.code == 200 {
			t.Errorf("%s should not serve the dashboard", path)
		}
	}
}
