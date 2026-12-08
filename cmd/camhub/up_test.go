package main

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

func TestResolveRoomSavesAndReuses(t *testing.T) {
	t.Setenv("CAMHUB_STATE", filepath.Join(t.TempDir(), "sub", "state.json"))

	a, created, err := resolveRoom("", false)
	if err != nil || !created || !protocol.ValidRoomID(a) {
		t.Fatalf("first: %q %v %v", a, created, err)
	}
	b, created, err := resolveRoom("", false)
	if err != nil || created || b != a {
		t.Fatalf("reuse: %q %v %v (want %q)", b, created, err, a)
	}
	c, created, err := resolveRoom("", true)
	if err != nil || !created || c == a {
		t.Fatalf("-new: %q %v %v", c, created, err)
	}
	if d, _, _ := resolveRoom("", false); d != c {
		t.Fatalf("-new was not saved: %q", d)
	}
	// an explicit room wins and is not saved
	explicit := "0123456789abcdef0123456789abcdef"
	if e, created, err := resolveRoom(explicit, false); err != nil || created || e != explicit {
		t.Fatalf("explicit: %q %v %v", e, created, err)
	}
	if f, _, _ := resolveRoom("", false); f != c {
		t.Fatalf("explicit room overwrote the saved one: %q", f)
	}
	if _, _, err := resolveRoom("../nope", false); err == nil {
		t.Fatal("invalid explicit room accepted")
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(os.Getenv("CAMHUB_STATE"))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("state file mode %v %v (want 0600)", st.Mode().Perm(), err)
		}
	}
}

func TestLoadRoomIgnoresGarbage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	t.Setenv("CAMHUB_STATE", p)
	if loadRoom() != "" {
		t.Fatal("room from a missing file")
	}
	for _, junk := range []string{"not json", `{"room":"../../etc"}`, `{}`} {
		_ = os.WriteFile(p, []byte(junk), 0o600)
		if got := loadRoom(); got != "" {
			t.Fatalf("%q gave room %q", junk, got)
		}
	}
}

func TestInviteLinkDefaultsAndSim(t *testing.T) {
	room := "0123456789abcdef0123456789abcdef"
	link, err := inviteLink("https://example.org/app/", room, "phone", "", nil, false)
	if err != nil || strings.Contains(link, "checks") || strings.Contains(link, "sim=1") {
		t.Fatalf("default link should carry no checks: %q %v", link, err)
	}
	if len(link) > 130 {
		t.Fatalf("default link is too long for a small QR code (%d chars): %s", len(link), link)
	}
	sim, err := inviteLink("https://example.org/app/", room, "phone", "", []string{"motion"}, true)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(sim)
	if u.Query().Get("sim") != "1" || !strings.HasPrefix(u.Fragment, "r="+room) {
		t.Fatalf("sim link %q", sim)
	}
	if got := pageWithSim("http://x/app/?a=1"); got != "http://x/app/?a=1&sim=1" {
		t.Fatalf("pageWithSim = %q", got)
	}
	if _, err := inviteLink("https://example.org/", room, "bad name!", "", nil, false); err == nil {
		t.Fatal("bad name accepted")
	}
}

func intp(n int) *int { return &n }

func TestFormatEnvelope(t *testing.T) {
	at := time.Date(2026, 12, 8, 15, 4, 5, 0, time.Local).UnixMilli()
	ev := func(typ, state string, count *int, conf float64) hub.Envelope {
		return hub.Envelope{Type: hub.TypeEvent, T: at, Device: "phone",
			Event: &protocol.Event{ID: "x-1", Type: typ, State: state, Count: count, Conf: conf}}
	}
	cases := []struct {
		e    hub.Envelope
		want string
	}{
		{ev("person_presence", "present", intp(2), 0.924), "15:04:05  phone: PERSON seen (2 people, 92%)"},
		{ev("person_presence", "present", intp(1), 0), "15:04:05  phone: PERSON seen (1 person)"},
		{ev("person_presence", "absent", intp(0), 0), "15:04:05  phone: person gone"},
		{ev("person_count", "count", intp(3), 0.9), "15:04:05  phone: 3 people in view"},
		{ev("motion", "present", nil, 0.08), "15:04:05  phone: MOTION"},
		{ev("motion", "absent", nil, 0), "15:04:05  phone: motion stopped"},
		{func() hub.Envelope { e := ev("object", "present", intp(1), 0.8); e.Label = "cat"; return e }(), "15:04:05  phone: CAT seen, 80%"},
		{hub.Envelope{Type: hub.TypeDeviceOffline, T: at, Device: "phone"}, "15:04:05  phone: disconnected"},
		{hub.Envelope{Type: hub.TypeDeviceStatus, T: at, Device: "phone", Status: "denied", Detail: "Permission denied"},
			"15:04:05  phone: camera was denied - Permission denied"},
		{hub.Envelope{Type: hub.TypeDeviceOnline, T: at, Device: "phone", Status: "idle",
			Checks: []protocol.Check{{ID: "c1", Type: "person_presence"}, {ID: "c2", Type: "object", Params: map[string]any{"label": "dog"}}}},
			"15:04:05  phone: connected, camera not started yet (tap Start camera on the device) (watching for person presence, a dog)"},
	}
	for _, c := range cases {
		got := formatEnvelope(c.e)
		if got != c.want {
			t.Errorf("got  %q\nwant %q", got, c.want)
		}
	}
	if formatEnvelope(hub.Envelope{Type: "something_new"}) != "" {
		t.Error("unknown envelope type produced output")
	}
}

func TestFormatSpatialAndLightEvents(t *testing.T) {
	at := time.Date(2026, 12, 8, 15, 4, 5, 0, time.Local).UnixMilli()
	ms := int64(300000)
	lvl := 0.412
	mk := func(typ, state string, count *int, label string) hub.Envelope {
		return hub.Envelope{Type: hub.TypeEvent, T: at, Device: "hall", Label: label,
			Event: &protocol.Event{ID: "x", Type: typ, State: state, Count: count}}
	}
	cases := []struct {
		e    hub.Envelope
		want string
	}{
		{mk("zone", "present", intp(2), "door"), `15:04:05  hall: zone "door" occupied (2)`},
		{mk("zone", "absent", intp(0), "door"), `15:04:05  hall: zone "door" empty`},
		{func() hub.Envelope { e := mk("zone", "dwell", intp(1), "door"); e.Event.Ms = &ms; return e }(),
			`15:04:05  hall: someone has stayed in zone "door" for 5 min`},
		{mk("line_crossing", "in", intp(3), "gate"), `15:04:05  hall: IN through line "gate" (3 inside)`},
		{mk("line_crossing", "out", intp(2), ""), `15:04:05  hall: OUT through line (2 inside)`},
		{func() hub.Envelope { e := mk("lights", "on", nil, ""); e.Event.Level = &lvl; return e }(),
			`15:04:05  hall: lights ON (brightness 41%)`},
		{mk("lights", "off", nil, ""), `15:04:05  hall: lights OFF`},
	}
	for _, c := range cases {
		if got := formatEnvelope(c.e); got != c.want {
			t.Errorf("got  %q\nwant %q", got, c.want)
		}
	}
	if humanDuration(45000) != "45 s" || humanDuration(5400000) != "1.5 h" {
		t.Errorf("humanDuration: %s %s", humanDuration(45000), humanDuration(5400000))
	}
}
