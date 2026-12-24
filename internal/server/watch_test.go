package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

func TestBlindReason(t *testing.T) {
	now := time.UnixMilli(1_000_000)
	beating := &protocol.Health{Beat: 7}
	for name, c := range map[string]struct {
		info *hub.DeviceInfo
		want string
	}{
		"offline":                         {nil, "the phone is offline"},
		"running and fresh":               {&hub.DeviceInfo{Status: "running", LastSeen: now.UnixMilli() - 10_000, Health: beating}, ""},
		"running but silent":              {&hub.DeviceInfo{Status: "running", LastSeen: now.UnixMilli() - 60_000, Health: beating}, "the phone stopped answering"},
		"an old page without a heartbeat": {&hub.DeviceInfo{Status: "running", LastSeen: now.UnixMilli() - 600_000}, ""},
		"stopped":                         {&hub.DeviceInfo{Status: "idle"}, "the camera is stopped"},
		"refused":                         {&hub.DeviceInfo{Status: "denied"}, "the phone refused camera access"},
		"frozen":                          {&hub.DeviceInfo{Status: "error", Detail: "no picture from the camera"}, "no picture from the camera"},
	} {
		if got := blindReason(c.info, now); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestCameraLostAndBack(t *testing.T) {
	e := newEnv(t)
	s := e.s
	owner := e.owner()
	id, secret := e.phone(owner, "kitchen")
	ch, stop := s.Bus.Subscribe()
	defer stop()
	alerts := func() (out []string) {
		for {
			select {
			case ev := <-ch:
				if ev.Type == hub.TypeCameraLost || ev.Type == hub.TypeCameraBack {
					out = append(out, ev.Type+" "+ev.Device+" "+ev.Detail)
				}
			default:
				return out
			}
		}
	}
	t0 := time.Now()
	// paired but never watched: quiet for an hour is not "lost"
	s.checkCameras(t0)
	s.checkCameras(t0.Add(time.Hour))
	if a := alerts(); len(a) != 0 {
		t.Fatalf("alert for a phone that never watched: %v", a)
	}

	c, _ := e.connect(id, secret)
	wsSend(t, c, map[string]any{"t": "state", "cam": map[string]any{"status": "running", "seq": 1, "health": map[string]any{"beat": 1, "battery": 55, "charging": true}}})
	eventually(t, "the camera is live", func() bool { l := s.liveByName()["kitchen"]; return l != nil && l.Status == "running" })
	s.checkCameras(s.now())
	if d, _ := s.Store.Device(id); !d.Watched {
		t.Fatal("watching was not remembered")
	}
	var list struct {
		Devices []deviceView `json:"devices"`
	}
	r := e.do("GET", "/api/devices", nil, owner, nil)
	r.json(&list)
	if d := list.Devices[0]; !d.Watching || d.Battery == nil || *d.Battery != 55 || d.Charging == nil || !*d.Charging {
		raw, _ := json.Marshal(d)
		t.Fatalf("view: %s", raw)
	}

	// the phone goes away: nothing before the grace period, one alert after it, no repeats
	_ = c.CloseNow()
	eventually(t, "the phone is offline", func() bool { return s.liveByName()["kitchen"] == nil })
	start := s.now()
	s.checkCameras(start)
	s.checkCameras(start.Add(30 * time.Second))
	if a := alerts(); len(a) != 0 {
		t.Fatalf("alert before the grace period: %v", a)
	}
	s.checkCameras(start.Add(61 * time.Second))
	s.checkCameras(start.Add(5 * time.Minute))
	if a := alerts(); len(a) != 1 || a[0] != "camera_lost kitchen the phone is offline" {
		t.Fatalf("lost: %v", a)
	}

	// it comes back
	c2, _ := e.connect(id, secret)
	wsSend(t, c2, map[string]any{"t": "state", "cam": map[string]any{"status": "running", "seq": 1}})
	eventually(t, "the camera is live again", func() bool { l := s.liveByName()["kitchen"]; return l != nil && l.Status == "running" })
	s.checkCameras(s.now())
	if a := alerts(); len(a) != 1 || a[0] != "camera_back kitchen " {
		t.Fatalf("back: %v", a)
	}
}

func TestBatteryIsBounded(t *testing.T) {
	d, ok := protocol.ParseDevice(json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"x","status":"running","health":{"beat":1,"battery":900}}}`))
	if !ok || d.Health == nil || d.Health.Battery != nil {
		t.Fatalf("an impossible battery level was kept: %+v", d.Health)
	}
}
