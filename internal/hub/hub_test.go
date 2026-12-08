package hub

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/baditaflorin/go-camera-mesh/internal/yproto"
)

func state(name, status string, events ...string) json.RawMessage {
	evs := ""
	for i, id := range events {
		if i > 0 {
			evs += ","
		}
		evs += fmt.Sprintf(`{"id":%q,"t":1,"check":"c1","type":"person_presence","state":"present","conf":0.9}`, id)
	}
	return json.RawMessage(fmt.Sprintf(
		`{"__peerId":"x","cam":{"v":1,"role":"camera","name":%q,"status":%q,"events":[%s]}}`, name, status, evs))
}

func types(es []Envelope) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Type)
	}
	return out
}

func TestOnlineDoesNotReplayOldEvents(t *testing.T) {
	h := New()
	out := h.Handle(yproto.Change{ClientID: 5, State: state("kitchen", "running", "a-1", "a-2"), Added: true})
	if got := types(out); len(got) != 1 || got[0] != TypeDeviceOnline {
		t.Fatalf("got %v", got)
	}
	if out[0].Device != "kitchen" {
		t.Fatalf("device = %q", out[0].Device)
	}
	// the same ring again, plus one new event: only the new one is delivered
	out = h.Handle(yproto.Change{ClientID: 5, State: state("kitchen", "running", "a-1", "a-2", "a-3")})
	if len(out) != 1 || out[0].Type != TypeEvent || out[0].Event.ID != "a-3" {
		t.Fatalf("got %+v", out)
	}
	// a heartbeat with nothing new produces nothing
	if out = h.Handle(yproto.Change{ClientID: 5, State: state("kitchen", "running", "a-1", "a-2", "a-3")}); len(out) != 0 {
		t.Fatalf("got %+v", out)
	}
}

func TestEventsDeliveredInOrderOnce(t *testing.T) {
	h := New()
	h.Handle(yproto.Change{ClientID: 5, State: state("porch", "running")})
	out := h.Handle(yproto.Change{ClientID: 5, State: state("porch", "running", "b-1", "b-2", "b-3")})
	if len(out) != 3 || out[0].Event.ID != "b-1" || out[2].Event.ID != "b-3" {
		t.Fatalf("got %+v", out)
	}
	if out = h.Handle(yproto.Change{ClientID: 5, State: state("porch", "running", "b-2", "b-3", "b-4")}); len(out) != 1 || out[0].Event.ID != "b-4" {
		t.Fatalf("got %+v", out)
	}
}

func TestStatusOfflineAndNonCamera(t *testing.T) {
	h := New()
	h.Handle(yproto.Change{ClientID: 5, State: state("hall", "loading")})
	out := h.Handle(yproto.Change{ClientID: 5, State: state("hall", "running")})
	if len(out) != 1 || out[0].Type != TypeDeviceStatus || out[0].Status != "running" {
		t.Fatalf("got %+v", out)
	}
	if len(h.Devices()) != 1 {
		t.Fatalf("devices = %+v", h.Devices())
	}
	out = h.Handle(yproto.Change{ClientID: 5, Removed: true})
	if len(out) != 1 || out[0].Type != TypeDeviceOffline || out[0].Device != "hall" {
		t.Fatalf("got %+v", out)
	}
	if len(h.Devices()) != 0 {
		t.Fatal("device still listed")
	}
	// removal of an unknown client, and states that are not camera nodes, are ignored
	if out = h.Handle(yproto.Change{ClientID: 9, Removed: true}); len(out) != 0 {
		t.Fatalf("got %+v", out)
	}
	if out = h.Handle(yproto.Change{ClientID: 9, State: json.RawMessage(`{"name":"somebody"}`)}); len(out) != 0 {
		t.Fatalf("got %+v", out)
	}
	hub := json.RawMessage(`{"cam":{"v":1,"role":"hub","name":"hub"}}`)
	if out = h.Handle(yproto.Change{ClientID: 9, State: hub}); len(out) != 0 {
		t.Fatalf("hub state treated as device: %+v", out)
	}
}

func TestHostileStateIsBounded(t *testing.T) {
	h := New()
	bad := json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"a\u0000b\n` + string(make([]byte, 0)) +
		`","status":"running","events":[{"id":"","type":"person_presence"},{"id":"ok-1","type":"bogus"},` +
		`{"id":"ok-2","t":1,"type":"motion","state":"present","conf":7}]}}`)
	out := h.Handle(yproto.Change{ClientID: 1, State: bad})
	if len(out) != 1 || out[0].Device != "ab" {
		t.Fatalf("got %+v", out)
	}
	bad2 := json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"ab","status":"running","events":[` +
		`{"id":"ok-3","t":1,"type":"motion","state":"present","conf":7}]}}`)
	out = h.Handle(yproto.Change{ClientID: 1, State: bad2})
	if len(out) != 1 || out[0].Event.Conf != 0 {
		t.Fatalf("conf out of range not cleared: %+v", out)
	}
}

func TestSeenIsBounded(t *testing.T) {
	d := &device{seen: map[string]struct{}{}}
	for i := 0; i < seenCap*3; i++ {
		d.remember(fmt.Sprint("id-", i))
	}
	if len(d.seen) != seenCap || len(d.order) != seenCap {
		t.Fatalf("seen = %d, order = %d", len(d.seen), len(d.order))
	}
}

func TestBusDropsOldestForSlowSubscriber(t *testing.T) {
	b := NewBus()
	ch, cancel := b.Subscribe()
	defer cancel()
	for i := 0; i < 300; i++ {
		b.Publish(Envelope{Type: TypeEvent, ClientID: uint32(i)})
	}
	if len(ch) != 256 {
		t.Fatalf("buffered = %d", len(ch))
	}
	first := <-ch
	if first.ClientID != 44 { // 300 published, oldest 44 dropped
		t.Fatalf("first = %d", first.ClientID)
	}
	cancel()
	cancel() // idempotent
	b.Publish(Envelope{})
}

func TestStatusDetailAndObjectLabel(t *testing.T) {
	h := New()
	denied := json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"phone","status":"denied","detail":"Permission denied"}}`)
	out := h.Handle(yproto.Change{ClientID: 3, State: denied})
	if len(out) != 1 || out[0].Type != TypeDeviceOnline || out[0].Status != "denied" || out[0].Detail != "Permission denied" {
		t.Fatalf("online: %+v", out)
	}
	// same status, new detail: reported; unchanged: silent
	again := json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"phone","status":"denied","detail":"Dismissed"}}`)
	if out = h.Handle(yproto.Change{ClientID: 3, State: again}); len(out) != 1 || out[0].Detail != "Dismissed" {
		t.Fatalf("detail change: %+v", out)
	}
	if out = h.Handle(yproto.Change{ClientID: 3, State: again}); len(out) != 0 {
		t.Fatalf("repeat: %+v", out)
	}
	obj := json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"phone","status":"running","detail":"",` +
		`"checks":[{"id":"c1","type":"object","params":{"label":"cat"}}],` +
		`"events":[{"id":"o-1","t":1,"check":"c1","type":"object","state":"present","conf":0.8}]}}`)
	out = h.Handle(yproto.Change{ClientID: 3, State: obj})
	var got *Envelope
	for i := range out {
		if out[i].Type == TypeEvent {
			got = &out[i]
		}
	}
	if got == nil || got.Label != "cat" {
		t.Fatalf("object event label: %+v", out)
	}
}

func TestZoneAndLineLabelsAreNames(t *testing.T) {
	h := New()
	st := json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"hall","status":"running",` +
		`"checks":[{"id":"z1","type":"zone","params":{"name":"door","x":0.1,"y":0.1,"w":0.5,"h":0.5}},` +
		`{"id":"l1","type":"line_crossing","params":{"name":"gate","x1":0,"y1":0.5,"x2":1,"y2":0.5}}],` +
		`"events":[{"id":"e-1","t":1,"check":"z1","type":"zone","state":"present","count":1},` +
		`{"id":"e-2","t":1,"check":"l1","type":"line_crossing","state":"in","count":2}]}}`)
	h.Handle(yproto.Change{ClientID: 8, State: json.RawMessage(`{"cam":{"v":1,"role":"camera","name":"hall","status":"running"}}`)})
	out := h.Handle(yproto.Change{ClientID: 8, State: st})
	labels := map[string]string{}
	for _, e := range out {
		if e.Type == TypeEvent {
			labels[e.Event.Check] = e.Label
		}
	}
	if labels["z1"] != "door" || labels["l1"] != "gate" {
		t.Fatalf("labels = %v", labels)
	}
}
