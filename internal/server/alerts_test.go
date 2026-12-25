package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

var eventSeq int

// sees makes the phone report one event.
func sees(t *testing.T, c *websocket.Conn, check, typ, state string, checks []protocol.Check) {
	t.Helper()
	eventSeq++
	wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{
		"v": 1, "role": "camera", "name": "x", "status": "running", "seq": eventSeq, "checks": checks,
		"events": []map[string]any{{"id": "e-" + time.Now().Format("150405.000000000"), "t": 1000, "check": check, "type": typ, "state": state}},
	}})
}

// next reads frames until one of the wanted kind arrives.
func next(t *testing.T, c *websocket.Conn, kind string) map[string]any {
	t.Helper()
	for i := 0; i < 10; i++ {
		m, err := wsRead(c)
		if err != nil {
			t.Fatalf("waiting for %q: %v", kind, err)
		}
		if m["t"] == kind {
			return m
		}
	}
	t.Fatalf("no %q frame", kind)
	return nil
}

func labels(m map[string]any) string {
	var out []string
	for _, c := range m["checks"].([]any) {
		c := c.(map[string]any)
		s := c["type"].(string)
		if p, ok := c["params"].(map[string]any); ok && p["label"] != nil {
			s += ":" + p["label"].(string)
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

type called struct {
	mu     sync.Mutex
	bodies []map[string]any
}

func (c *called) n() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.bodies) }

func TestRulesTellThePhoneWhatToWatchAndActOnIt(t *testing.T) {
	got := &called{}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		got.mu.Lock()
		got.bodies = append(got.bodies, b)
		got.mu.Unlock()
	}))
	defer target.Close()

	e := newEnv(t)
	own := e.owner()
	e.s.cfg.ActionsAllowPrivate = true // the test target is on this machine
	e.s.actions = e.s.actionClient()
	id, secret := e.phone(own, "drive")
	c, ok := e.connect(id, secret)
	defer c.CloseNow()
	if labels(ok) != "person_presence" || ok["photos"] != false {
		t.Fatalf("ok: %v", ok)
	}

	var act struct{ ID, Host, URL string }
	if r := e.do("POST", "/api/actions", map[string]any{"name": "light", "url": target.URL + "/hook/SECRETPART"}, own, nil); r.code != 200 {
		t.Fatalf("add action: %d %s", r.code, r.body)
	} else {
		r.json(&act)
		if strings.Contains(string(r.body), "SECRETPART") || act.Host == "" {
			t.Errorf("an action's address must show only its host: %s", r.body)
		}
	}

	r := e.do("POST", "/api/rules", map[string]any{"thing": "car", "only_away": true, "notify": true, "photo": true, "beep": true, "say": "hello", "action_id": act.ID}, own, nil)
	if r.code != 200 {
		t.Fatalf("add rule: %d %s", r.code, r.body)
	}
	var rule store.Rule
	r.json(&rule)
	assign := next(t, c, "assign")
	if labels(assign) != "object:car person_presence" || assign["photos"] != true {
		t.Fatalf("the phone is not told to look for cars: %v", assign)
	}

	alerts, cancel := e.s.Bus.Subscribe()
	defer cancel()
	car := []protocol.Check{{ID: "car", Type: protocol.TypeObject, Params: map[string]any{"label": "car"}}}
	// what a phone says first is history, not news
	wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{"v": 1, "role": "camera", "name": "drive", "status": "running", "seq": 0, "checks": car}})
	sees(t, c, "car", "object", "present", car)

	m := next(t, c, "act")
	photo, _ := m["photo"].(string)
	if m["beep"] != true || m["say"] != "hello" || !photoIDRe.MatchString(photo) {
		t.Fatalf("act: %v", m)
	}
	var pic bytes.Buffer
	if err := jpeg.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 64, 48)), nil); err != nil {
		t.Fatal(err)
	}
	wsSend(t, c, map[string]any{"t": "photo", "id": photo, "jpeg": base64.StdEncoding.EncodeToString(pic.Bytes())})

	var alert hub.Envelope
	for alert.Type != hub.TypeAlert {
		select {
		case alert = <-alerts:
		case <-time.After(5 * time.Second):
			t.Fatal("no alert")
		}
	}
	if alert.Photo != photo || alert.Detail != "car" || !alert.Notify || alert.Device != "drive" {
		t.Errorf("alert: %+v", alert)
	}
	n, ok2 := notificationFor(alert)
	if !ok2 || n.Title != "A car at drive" || n.Image != "/api/photos/"+photo {
		t.Errorf("notification: %+v", n)
	}
	eventually(t, "the action is called", func() bool { return got.n() == 1 })
	if b := got.bodies[0]; b["camera"] != "drive" || b["thing"] != "car" || b["text"] != "A car at drive" {
		t.Errorf("action body: %v", b)
	}

	// the picture: only logged-in people, and only real ids
	if r := e.do("GET", "/api/photos/"+photo, nil, nil, nil); r.code != 401 {
		t.Errorf("photo without login: %d", r.code)
	}
	if r := e.do("GET", "/api/photos/"+photo, nil, own, nil); r.code != 200 || r.h.Get("Content-Type") != "image/jpeg" || !bytes.Equal(r.body, pic.Bytes()) {
		t.Errorf("photo: %d %s", r.code, r.h.Get("Content-Type"))
	}
	if r := e.do("GET", "/api/photos/..%2Fstate.json", nil, own, nil); r.code == 200 {
		t.Error("a path got through the photo address")
	}

	// the same thing again straight away: counted once, not alerted again
	sees(t, c, "car", "object", "absent", car)
	sees(t, c, "car", "object", "present", car)
	var sum struct {
		Text   string
		Totals map[string]int
	}
	eventually(t, "summary", func() bool {
		e.do("GET", "/api/summary?tz=Europe/Bucharest", nil, own, nil).json(&sum)
		return sum.Totals["car"] == 1
	})
	if sum.Text != "Today: 1 car." {
		t.Errorf("summary: %q", sum.Text)
	}

	// home: the same kind of thing stays quiet
	if r := e.do("PUT", "/api/mode", map[string]any{"home": true}, own, nil); r.code != 200 {
		t.Fatalf("mode: %d", r.code)
	}
	e.s.engine.mu.Lock()
	clear(e.s.engine.fired)
	e.s.engine.mu.Unlock()
	sees(t, c, "car", "object", "absent", car)
	sees(t, c, "car", "object", "present", car)
	time.Sleep(300 * time.Millisecond)
	if got.n() != 1 {
		t.Errorf("an alert fired while home: %d calls", got.n())
	}

	// removing the rule: the camera stops looking for cars
	if r := e.do("DELETE", "/api/rules/"+rule.ID, nil, own, nil); r.code != 200 {
		t.Fatalf("delete: %d", r.code)
	}
	if after := next(t, c, "assign"); labels(after) != "person_presence" || after["photos"] != false {
		t.Errorf("after deleting: %v", after)
	}
}

func TestPhotosMustBeAskedFor(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	var pic bytes.Buffer
	_ = jpeg.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil)
	b64 := base64.StdEncoding.EncodeToString(pic.Bytes())
	p := e.s.photos
	if err := p.save("cam", "0123456789abcdef", b64, now); err == nil {
		t.Error("an unasked picture was kept")
	}
	id, _ := p.expect("cam", now)
	if err := p.save("other", id, b64, now); err == nil {
		t.Error("another camera's picture was kept")
	}
	if err := p.save("cam", id, base64.StdEncoding.EncodeToString([]byte("<html>")), now); err == nil {
		t.Error("something that is not a JPEG was kept")
	}
	if err := p.save("cam", id, b64, now); err == nil {
		t.Error("the same request was used twice")
	}
	id, _ = p.expect("cam", now)
	if err := p.save("cam", id, b64, now.Add(time.Minute)); err == nil {
		t.Error("a late picture was kept")
	}
	id, _ = p.expect("cam", now)
	if err := p.save("cam", id, b64, now); err != nil {
		t.Fatal(err)
	}
	p.prune(now.Add(photoKeep + time.Hour))
	if _, ok := p.read(id); ok || p.count() != 0 {
		t.Error("an old picture stayed")
	}
}

func TestAreasAndThatWasWrong(t *testing.T) {
	e := newEnv(t)
	own := e.owner()
	viewer := e.viewer(own)
	id, secret := e.phone(own, "yard")
	c, _ := e.connect(id, secret)
	defer c.CloseNow()

	area := map[string]any{"id": "zone1", "type": "zone", "params": map[string]any{"name": "Gate", "label": "car", "x": 0.1, "y": 0.1, "w": 0.5, "h": 0.5, "minConfidence": 0.9}}
	wsSend(t, c, map[string]any{"t": "areas", "checks": []any{area}})
	got := next(t, c, "assign")
	if labels(got) != "person_presence zone:car" {
		t.Fatalf("areas: %v", got)
	}
	var devs struct{ Devices []deviceView }
	e.do("GET", "/api/devices", nil, own, nil).json(&devs)
	if len(devs.Devices[0].Areas) != 1 || devs.Devices[0].Areas[0].Params["minConfidence"] != nil {
		t.Errorf("stored areas: %+v", devs.Devices[0].Areas)
	}
	// only areas, lines and lights may come from there
	if r := e.do("PUT", "/api/devices/"+id+"/areas", map[string]any{"areas": []any{map[string]any{"id": "m", "type": "motion"}}}, own, nil); r.code != 400 {
		t.Errorf("a motion check was accepted as an area: %d", r.code)
	}

	wrong := func(cookie *http.Cookie, delta int) resp {
		return e.do("POST", "/api/devices/"+id+"/feedback", map[string]any{"thing": "person", "delta": delta}, cookie, nil)
	}
	if r := wrong(viewer, 1); r.code != 403 {
		t.Errorf("a viewer changed a camera: %d", r.code)
	}
	for i := 0; i < store.MaxStrictness+2; i++ {
		if r := wrong(own, 1); r.code != 200 {
			t.Fatalf("feedback: %d %s", r.code, r.body)
		}
	}
	e.do("GET", "/api/devices", nil, own, nil).json(&devs)
	d := devs.Devices[0]
	if d.Strict["person"] != store.MaxStrictness || d.Checks[0].Params["minConfidence"] != 0.85 {
		t.Errorf("strictness: %v %+v", d.Strict, d.Checks[0])
	}
	if r := wrong(own, 0); r.code != 200 {
		t.Fatalf("reset: %d", r.code)
	}
	devs.Devices = nil
	e.do("GET", "/api/devices", nil, own, nil).json(&devs)
	if len(devs.Devices[0].Strict) != 0 || devs.Devices[0].Checks[0].Params["minConfidence"] != nil {
		t.Errorf("back to normal: %+v", devs.Devices[0])
	}

	// removing the area from the dashboard reaches the phone
	for len(got["checks"].([]any)) != 1 {
		if r := e.do("PUT", "/api/devices/"+id+"/areas", map[string]any{"areas": []any{}}, own, nil); r.code != 200 {
			t.Fatalf("remove: %d", r.code)
		}
		got = next(t, c, "assign")
	}
}

func TestRuleChecks(t *testing.T) {
	e := newEnv(t)
	own := e.owner()
	viewer := e.viewer(own)
	ok := map[string]any{"thing": "person", "notify": true}
	bad := []map[string]any{
		{"thing": "parcel", "notify": true},
		{"thing": "person"},
		{"thing": "person", "notify": true, "from": "22:00"},
		{"thing": "person", "notify": true, "from": "25:00", "to": "06:00"},
		{"thing": "person", "notify": true, "tz": "Mars/Base"},
		{"thing": "person", "notify": true, "camera_id": "nope"},
		{"thing": "person", "action_id": "nope"},
		{"thing": "person", "say": strings.Repeat("a", 81)},
		{"thing": "person", "notify": true, "every_min": -1},
	}
	for _, b := range bad {
		if r := e.do("POST", "/api/rules", b, own, nil); r.code != 400 {
			t.Errorf("%v: %d %s", b, r.code, r.body)
		}
	}
	if r := e.do("POST", "/api/rules", ok, viewer, nil); r.code != 403 {
		t.Errorf("viewer added a rule: %d", r.code)
	}
	if r := e.do("GET", "/api/rules", nil, viewer, nil); r.code != 200 {
		t.Errorf("viewer cannot read rules: %d", r.code)
	}
	if r := e.do("GET", "/api/actions", nil, viewer, nil); r.code != 403 {
		t.Errorf("viewer read actions: %d", r.code)
	}
}

func TestHoursCanRunOverMidnight(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, "2026-05-02T"+s+":00Z")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	night := store.Rule{From: "22:00", To: "06:00", TZ: "UTC"}
	for s, want := range map[string]bool{"21:59": false, "22:00": true, "03:00": true, "06:00": false, "12:00": false} {
		if within(night, at(s)) != want {
			t.Errorf("night at %s", s)
		}
	}
	// 20:30 UTC is 23:30 in Bucharest in May
	if !within(store.Rule{From: "23:00", To: "23:59", TZ: "Europe/Bucharest"}, at("20:30")) {
		t.Error("the rule's own time zone is not used")
	}
}

func TestActionsCannotReachInside(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.10.10.20", "192.168.1.1", "172.16.0.1", "169.254.169.254", "100.64.0.1", "0.0.0.0", "::1", "fd00::1", "fe80::1", "::ffff:127.0.0.1", "224.0.0.1", "64:ff9b::a00:1"} {
		if publicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s counts as public", s)
		}
	}
	for _, s := range []string{"1.1.1.1", "93.184.216.34", "2606:4700::1111"} {
		if !publicAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s does not count as public", s)
		}
	}
	e := newEnv(t)
	own := e.owner()
	for _, u := range []string{"http://example.com/x", "https://127.0.0.1/x", "https://localhost/x", "https://[::1]:8480/", "https://user:pw@example.com/", "ftp://example.com", "https://169.254.169.254/latest"} {
		if r := e.do("POST", "/api/actions", map[string]any{"name": "a", "url": u}, own, nil); r.code != 400 {
			t.Errorf("%s was accepted: %d", u, r.code)
		}
	}
	// a name that resolves to this machine is refused when connecting
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "no") }))
	defer srv.Close()
	err := e.s.callAction(t.Context(), store.Action{URL: "https://localtest.invalid./hook/SECRETPART"}, map[string]any{})
	if err == nil || strings.Contains(err.Error(), "SECRETPART") {
		t.Errorf("unreachable action: %v", err)
	}
	if _, err := e.s.actionClient().Get(srv.URL); err == nil || !strings.Contains(err.Error(), "not on the public internet") {
		t.Errorf("connecting inside was not stopped: %v", err)
	}
}

func TestSummaryGoesOutOnceADay(t *testing.T) {
	e := newEnv(t)
	own := e.owner()
	if r := e.do("PUT", "/api/summary-settings", map[string]any{"at": "21:00", "tz": "UTC"}, own, nil); r.code != 200 {
		t.Fatalf("set: %d %s", r.code, r.body)
	}
	if err := e.s.Store.SummarySent(""); err != nil {
		t.Fatal(err)
	}
	e.s.sendSummary(time.Date(2026, 5, 2, 20, 59, 0, 0, time.UTC))
	if got := e.s.Store.Settings().SummarySent; got != "" {
		t.Errorf("sent early: %s", got)
	}
	e.s.sendSummary(time.Date(2026, 5, 2, 21, 0, 0, 0, time.UTC))
	if got := e.s.Store.Settings().SummarySent; got != "2026-05-02" {
		t.Errorf("not sent: %q", got)
	}
}
