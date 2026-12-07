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
	link, err := MakeLink("https://example.org/mesh-camera-node/", room, "front door", checks)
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
		"fragment in base": func() error { _, e := MakeLink("https://x/#a", room, "k", good); return e },
		"bad room":         func() error { _, e := MakeLink("https://x/", "../etc", "k", good); return e },
		"bad name":         func() error { _, e := MakeLink("https://x/", room, "k<script>", good); return e },
		"empty name":       func() error { _, e := MakeLink("https://x/", room, "", good); return e },
		"bad type": func() error {
			_, e := MakeLink("https://x/", room, "k", []Check{{ID: "c1", Type: "telepathy"}})
			return e
		},
		"dup id": func() error { _, e := MakeLink("https://x/", room, "k", []Check{good[0], good[0]}); return e },
		"object w/o label": func() error {
			_, e := MakeLink("https://x/", room, "k", []Check{{ID: "c1", Type: TypeObject}})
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
