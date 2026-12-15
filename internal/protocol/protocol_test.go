package protocol

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestMakeLinkRoundTripsThroughJS(t *testing.T) {
	room, _ := NewRoomID()
	checks := []Check{{ID: "c1", Type: TypePersonPresence, Params: map[string]any{"minConfidence": 0.6}},
		{ID: "c2", Type: TypeObject, Params: map[string]any{"label": "cat"}}}
	link, err := MakeLink("https://example.org/mesh-camera-node/", room, "front door", "", checks)
	if err != nil {
		t.Fatal(err)
	}
	base, frag, _ := strings.Cut(link, "#")
	if base != "https://example.org/mesh-camera-node/" {
		t.Fatalf("base = %q", base)
	}
	// mesh-common reads the fragment with encodeURIComponent semantics: no '+' for spaces,
	// no raw '&' or '=' inside values.
	if strings.Contains(frag, "+") || strings.Count(frag, "&") != 1 {
		t.Fatalf("fragment not safely encoded: %s", frag)
	}
	vals, err := url.ParseQuery(frag)
	if err != nil || vals.Get("r") != room {
		t.Fatalf("r = %q, %v", vals.Get("r"), err)
	}
	var x LinkExtra
	if err := json.Unmarshal([]byte(vals.Get("x")), &x); err != nil {
		t.Fatal(err)
	}
	if x.V != 1 || x.Name != "front door" || len(x.Checks) != 2 || x.Checks[1].Params["label"] != "cat" {
		t.Fatalf("x = %+v", x)
	}
}

func TestMakeLinkRejectsBadInput(t *testing.T) {
	room, _ := NewRoomID()
	good := []Check{{ID: "c1", Type: TypeMotion}}
	cases := map[string]func() error{
		"fragment in base": func() error { _, e := MakeLink("https://x/#a", room, "k", "", good); return e },
		"bad room":         func() error { _, e := MakeLink("https://x/", "../etc", "k", "", good); return e },
		"bad name":         func() error { _, e := MakeLink("https://x/", room, "k<script>", "", good); return e },
		"empty name":       func() error { _, e := MakeLink("https://x/", room, "", "", good); return e },
		"bad type": func() error {
			_, e := MakeLink("https://x/", room, "k", "", []Check{{ID: "c1", Type: "telepathy"}})
			return e
		},
		"dup id": func() error { _, e := MakeLink("https://x/", room, "k", "", []Check{good[0], good[0]}); return e },
		"object w/o label": func() error {
			_, e := MakeLink("https://x/", room, "k", "", []Check{{ID: "c1", Type: TypeObject}})
			return e
		},
	}
	for name, f := range cases {
		if f() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRoomIDs(t *testing.T) {
	a, _ := NewRoomID()
	b, _ := NewRoomID()
	if a == b || len(a) != 32 || !ValidRoomID(a) {
		t.Fatalf("ids %q %q", a, b)
	}
	if RoomName("mesh-camera-node", a) != "mesh-camera-node:"+a {
		t.Fatal("room name")
	}
}

func TestParseDeviceRejectsOtherRolesAndVersions(t *testing.T) {
	for _, s := range []string{
		`{"cam":{"v":1,"role":"hub","name":"x"}}`,
		`{"cam":{"v":2,"role":"camera","name":"x"}}`,
		`{"cam":"nope"}`,
		`{}`,
		`not json`,
	} {
		if _, ok := ParseDevice(json.RawMessage(s)); ok {
			t.Errorf("accepted %s", s)
		}
	}
	d, ok := ParseDevice(json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"  "}}`))
	if !ok || d.Name != "unnamed" {
		t.Fatalf("blank name = %+v %v", d, ok)
	}
}

func TestSpatialAndLightChecksValidate(t *testing.T) {
	zone := func(p map[string]any) Check { return Check{ID: "z1", Type: TypeZone, Params: p} }
	line := func(p map[string]any) Check { return Check{ID: "l1", Type: TypeLineCrossing, Params: p} }
	lights := func(p map[string]any) Check { return Check{ID: "k1", Type: TypeLights, Params: p} }
	good := []Check{
		zone(map[string]any{"name": "door", "x": 0.6, "y": 0.2, "w": 0.3, "h": 0.7}),
		zone(map[string]any{"name": "all", "x": 0.0, "y": 0.0, "w": 1.0, "h": 1.0, "dwellMs": 60000.0, "label": "dog"}),
		line(map[string]any{"name": "door", "x1": 0.5, "y1": 0.0, "x2": 0.5, "y2": 1.0, "invert": true}),
		lights(nil),
		lights(map[string]any{"onAbove": 0.4, "offBelow": 0.2, "stableMs": 5000.0}),
	}
	for i, c := range good {
		if err := c.Validate(); err != nil {
			t.Errorf("good[%d] rejected: %v", i, err)
		}
	}
	bad := map[string]Check{
		"zone no name":      zone(map[string]any{"x": 0.1, "y": 0.1, "w": 0.2, "h": 0.2}),
		"zone bad name":     zone(map[string]any{"name": "<b>", "x": 0.1, "y": 0.1, "w": 0.2, "h": 0.2}),
		"zone missing h":    zone(map[string]any{"name": "d", "x": 0.1, "y": 0.1, "w": 0.2}),
		"zone w zero":       zone(map[string]any{"name": "d", "x": 0.1, "y": 0.1, "w": 0.0, "h": 0.2}),
		"zone outside":      zone(map[string]any{"name": "d", "x": 0.8, "y": 0.1, "w": 0.4, "h": 0.2}),
		"zone negative":     zone(map[string]any{"name": "d", "x": -0.1, "y": 0.1, "w": 0.2, "h": 0.2}),
		"zone string num":   zone(map[string]any{"name": "d", "x": "0.1", "y": 0.1, "w": 0.2, "h": 0.2}),
		"line same point":   line(map[string]any{"name": "d", "x1": 0.5, "y1": 0.5, "x2": 0.5, "y2": 0.5}),
		"line out of range": line(map[string]any{"name": "d", "x1": 0.5, "y1": 0.0, "x2": 1.5, "y2": 1.0}),
		"line no name":      line(map[string]any{"x1": 0.5, "y1": 0.0, "x2": 0.5, "y2": 1.0}),
		"invert not bool":   line(map[string]any{"name": "d", "x1": 0.1, "y1": 0.0, "x2": 0.5, "y2": 1.0, "invert": "yes"}),
		"lights inverted":   lights(map[string]any{"onAbove": 0.2, "offBelow": 0.4}),
		"lights range":      lights(map[string]any{"onAbove": 2.0}),
		"confidence range":  {ID: "p", Type: TypePersonPresence, Params: map[string]any{"minConfidence": 3.0}},
		"hold negative":     {ID: "p", Type: TypePersonPresence, Params: map[string]any{"absentAfterMs": -5.0}},
	}
	for name, c := range bad {
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseDeviceSanitizesNewEventFields(t *testing.T) {
	d, ok := ParseDevice(json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"x","events":[` +
		`{"id":"a-1","type":"lights","state":"on","level":7.5,"ms":-3},` +
		`{"id":"a-2","type":"lights","state":"off","level":0.1},` +
		`{"id":"a-3","type":"zone","state":"dwell","ms":90000}]}}`))
	if !ok || len(d.Events) != 3 {
		t.Fatalf("%+v %v", d, ok)
	}
	if d.Events[0].Level != nil || d.Events[0].Ms != nil {
		t.Errorf("out-of-range fields kept: %+v", d.Events[0])
	}
	if d.Events[1].Level == nil || *d.Events[1].Level != 0.1 {
		t.Errorf("valid level lost: %+v", d.Events[1])
	}
	if d.Events[2].Ms == nil || *d.Events[2].Ms != 90000 {
		t.Errorf("valid ms lost: %+v", d.Events[2])
	}
}

func TestMakeLinkPassword(t *testing.T) {
	room, _ := NewRoomID()
	link, err := MakeLink("https://example.org/app/", room, "phone", "p&ss w=rd+1", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, frag, _ := strings.Cut(link, "#")
	if strings.Contains(frag, "+") || strings.Count(frag, "&") != 1 {
		t.Fatalf("fragment not safely encoded: %s", frag)
	}
	vals, _ := url.ParseQuery(frag)
	var x LinkExtra
	if err := json.Unmarshal([]byte(vals.Get("x")), &x); err != nil || x.Password != "p&ss w=rd+1" {
		t.Fatalf("x = %+v, %v", x, err)
	}
	// no password: the field is absent, so old links stay as short as before
	plain, _ := MakeLink("https://example.org/app/", room, "phone", "", nil)
	if strings.Contains(plain, "pw") {
		t.Fatalf("link without a password mentions pw: %s", plain)
	}
	if _, err := MakeLink("https://example.org/app/", room, "phone", "short", nil); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestParseDeviceDropsInvalidReportedChecks(t *testing.T) {
	raw := `{"cam":{"v":1,"role":"camera","name":"p","status":"running","checks":[
	  {"id":"ok","type":"person_presence"},
	  {"id":"bad id!","type":"motion"},
	  {"id":"z","type":"zone","params":{"name":"<script>x</script>","x":0.1,"y":0.1,"w":0.2,"h":0.2}},
	  {"id":"big","type":"motion","params":{"x":"` + strings.Repeat("a", 600) + `"}},
	  {"id":"t","type":"telepathy"}]}}`
	d, ok := ParseDevice([]byte(raw))
	if !ok {
		t.Fatal("refused")
	}
	if len(d.Checks) != 1 || d.Checks[0].ID != "ok" {
		t.Errorf("kept %+v, want only the valid check", d.Checks)
	}
}
