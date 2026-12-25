package server

import (
	"strings"
	"testing"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
)

func (e *env) alerts(ch <-chan hub.Envelope) (out []string) {
	for {
		select {
		case ev := <-ch:
			switch ev.Type {
			case hub.TypeCameraLost, hub.TypeCameraBack, hub.TypeBatteryLow:
				out = append(out, ev.Type+" "+ev.Device+" "+ev.Detail)
			}
		default:
			return out
		}
	}
}

func (e *env) running(id, secret, name string, health map[string]any) {
	e.t.Helper()
	c, _ := e.connect(id, secret)
	wsSend(e.t, c, map[string]any{"t": "state", "cam": map[string]any{"status": "running", "seq": 1, "health": health}})
	eventually(e.t, "the camera is live", func() bool { l := e.s.liveByName()[name]; return l != nil && l.Status == "running" })
}

func TestRenameCamera(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	viewer := e.viewer(owner)
	id, secret := e.phone(owner, "kitchen")
	e.phone(owner, "hall")
	c, _ := e.connect(id, secret)
	wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{"status": "running", "seq": 1}})
	eventually(t, "the camera is live", func() bool { return e.s.liveByName()["kitchen"] != nil })
	events, stop := e.s.Bus.Subscribe()
	defer stop()

	if r := e.do("PATCH", "/api/devices/"+id, map[string]any{"name": "Baby room"}, viewer, nil); r.code != 403 {
		t.Fatalf("a viewer renamed: %d", r.code)
	}
	for body, want := range map[string]int{"HALL": 409, "no/slash": 400, "": 400} {
		if r := e.do("PATCH", "/api/devices/"+id, map[string]any{"name": body}, owner, nil); r.code != want {
			t.Fatalf("rename to %q: %d %s", body, r.code, r.body)
		}
	}
	if r := e.do("PATCH", "/api/devices/"+id, map[string]any{}, owner, nil); r.code != 400 {
		t.Fatalf("nothing to change: %d", r.code)
	}
	if r := e.do("PATCH", "/api/devices/"+id, map[string]any{"name": "Baby room"}, owner, nil); r.code != 200 {
		t.Fatalf("rename: %d %s", r.code, r.body)
	}
	// the phone is told on the line it has, and the camera never looks offline
	msg, err := wsRead(c)
	if err != nil || msg["t"] != "assign" || msg["name"] != "Baby room" {
		t.Fatalf("after renaming: %v %v", msg, err)
	}
	if e.s.liveByName()["baby room"] == nil {
		t.Fatal("not live under the new name")
	}
	wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{"status": "error", "seq": 2}})
	eventually(t, "the next state uses the new name", func() bool { l := e.s.liveByName()["baby room"]; return l != nil && l.Status == "error" })
	for len(events) > 0 {
		if ev := <-events; ev.Type == hub.TypeDeviceOffline || ev.Device == "kitchen" {
			t.Fatalf("a rename announced %s for %q", ev.Type, ev.Device)
		}
	}
	// and a later connection is told the same
	if _, ok := e.connect(id, secret); ok["name"] != "Baby room" {
		t.Fatalf("name after reconnecting: %v", ok["name"])
	}
}

func TestNewLinkMovesTheCamera(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	id, secret := e.phone(owner, "kitchen")
	old, _ := e.connect(id, secret)

	link := func() string {
		var out struct{ Link string }
		r := e.do("POST", "/api/devices/"+id+"/link", nil, owner, nil)
		if r.code != 200 {
			t.Fatalf("link: %d %s", r.code, r.body)
		}
		r.json(&out)
		return out.Link[strings.Index(out.Link, "=")+1:]
	}
	first, second := link(), link()
	if r := e.do("POST", "/api/enroll", map[string]string{"token": first}, nil, nil); r.code != 403 {
		t.Fatalf("an older link still works: %d", r.code)
	}
	var d struct{ ID, Secret, Name string }
	r := e.do("POST", "/api/enroll", map[string]string{"token": second}, nil, nil)
	if r.code != 200 {
		t.Fatalf("enroll: %d %s", r.code, r.body)
	}
	r.json(&d)
	if d.ID != id || d.Name != "kitchen" || d.Secret == secret {
		t.Fatalf("not the same camera with a new key: %+v", d)
	}
	if m, err := wsRead(old); err != nil || m["t"] != "revoked" {
		t.Fatalf("the old phone was not told: %v %v", m, err)
	}
	if _, ok := e.s.Store.AuthDevice(id, secret); ok {
		t.Fatal("the old key still works")
	}
	if len(e.s.Store.Devices()) != 1 {
		t.Fatal("a second camera appeared")
	}
	if r := e.do("POST", "/api/devices/nope/link", nil, owner, nil); r.code != 404 {
		t.Fatalf("unknown camera: %d", r.code)
	}
}

func TestPausedAlerts(t *testing.T) {
	e := newEnv(t)
	s := e.s
	owner := e.owner()
	id, secret := e.phone(owner, "kitchen")
	ch, stop := s.Bus.Subscribe()
	defer stop()
	e.running(id, secret, "kitchen", map[string]any{"beat": 1})
	s.checkCameras(s.now())

	for _, bad := range []int{-1, 1441} {
		if r := e.do("PATCH", "/api/devices/"+id, map[string]any{"pause_minutes": bad}, owner, nil); r.code != 400 {
			t.Fatalf("pause %d: %d", bad, r.code)
		}
	}
	if r := e.do("PATCH", "/api/devices/"+id, map[string]any{"pause_minutes": 60}, owner, nil); r.code != 200 {
		t.Fatalf("pause: %d %s", r.code, r.body)
	}
	var list struct {
		Devices []deviceView `json:"devices"`
	}
	e.do("GET", "/api/devices", nil, owner, nil).json(&list)
	if list.Devices[0].PausedUntil <= s.now().UnixMilli() {
		t.Fatal("the pause is not shown")
	}
	s.closeDevices()
	eventually(t, "the phone is offline", func() bool { return s.liveByName()["kitchen"] == nil })
	start := s.now()
	s.checkCameras(start)
	s.checkCameras(start.Add(10 * time.Minute))
	if a := e.alerts(ch); len(a) != 0 {
		t.Fatalf("alert while paused: %v", a)
	}
	// the pause runs out and the camera is still gone: now it is said
	s.checkCameras(start.Add(61 * time.Minute))
	if a := e.alerts(ch); len(a) != 1 || a[0] != "camera_lost kitchen the phone is offline" {
		t.Fatalf("after the pause: %v", a)
	}
}

func TestBatteryLowIsSaidOnce(t *testing.T) {
	e := newEnv(t)
	s := e.s
	owner := e.owner()
	id, secret := e.phone(owner, "kitchen")
	ch, stop := s.Bus.Subscribe()
	defer stop()
	c, _ := e.connect(id, secret)
	seq := 0
	report := func(level int, charging bool) {
		seq++
		wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{"status": "running", "seq": seq, "health": map[string]any{"beat": seq, "battery": level, "charging": charging}}})
		eventually(t, "the report arrived", func() bool {
			l := s.liveByName()["kitchen"]
			return l != nil && l.Health != nil && l.Health.Beat == int64(seq)
		})
		s.checkCameras(s.now())
	}
	report(19, true) // charging: nothing to do
	report(19, false)
	report(15, false)
	if a := e.alerts(ch); len(a) != 1 || a[0] != "battery_low kitchen 19%" {
		t.Fatalf("first time: %v", a)
	}
	report(25, false) // not yet recovered
	report(18, false)
	if a := e.alerts(ch); len(a) != 0 {
		t.Fatalf("said again: %v", a)
	}
	report(40, true)
	report(12, false)
	if a := e.alerts(ch); len(a) != 1 || a[0] != "battery_low kitchen 12%" {
		t.Fatalf("after charging: %v", a)
	}
	n, ok := notificationFor(hub.Envelope{Type: hub.TypeBatteryLow, Device: "kitchen", Detail: "12%"})
	if !ok || !n.Alert || n.Tag != "battery:kitchen" || !strings.Contains(n.Body, "12%") {
		t.Fatalf("notification: %+v", n)
	}
}
