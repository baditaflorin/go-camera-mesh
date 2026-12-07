package yproto

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/lib0"
)

// payload builds an awareness update body the way y-protocols encodes it.
func payload(entries ...struct {
	id, clock uint64
	state     string
}) []byte {
	var e lib0.Encoder
	e.WriteVarUint(uint64(len(entries)))
	for _, x := range entries {
		e.WriteVarUint(x.id)
		e.WriteVarUint(x.clock)
		e.WriteVarString(x.state)
	}
	return e.Bytes()
}

type ent = struct {
	id, clock uint64
	state     string
}

func TestFixedMessages(t *testing.T) {
	if got := SyncStep1Message(); !bytes.Equal(got, []byte{0, 0, 1, 0}) {
		t.Errorf("step1 = %x", got)
	}
	if got := SyncStep2EmptyMessage(); !bytes.Equal(got, []byte{0, 1, 2, 0, 0}) {
		t.Errorf("step2 = %x", got)
	}
	if got := QueryAwarenessMessage(); !bytes.Equal(got, []byte{3}) {
		t.Errorf("query = %x", got)
	}
}

func TestLocalStateEncoding(t *testing.T) {
	a := NewAwareness(7)
	msg, err := a.SetLocalState(map[string]int{"a": 1})
	if err != nil {
		t.Fatal(err)
	}
	// message type 1, body length 11, count 1, client 7, clock 1, len 7, {"a":1}
	want := append([]byte{1, 11, 1, 7, 1, 7}, []byte(`{"a":1}`)...)
	if !bytes.Equal(msg, want) {
		t.Fatalf("got %x want %x", msg, want)
	}
	c, err := Classify(msg)
	if err != nil || c.Type != MsgAwareness {
		t.Fatalf("classify = %+v, %v", c, err)
	}
	// A second Awareness (a browser) must accept it: clock 1 beats unknown clock 0.
	b := NewAwareness(9)
	ch, err := b.Apply(c.Payload)
	if err != nil || len(ch) != 1 || !ch[0].Added || ch[0].ClientID != 7 {
		t.Fatalf("apply = %+v, %v", ch, err)
	}
}

func TestApplyClockRules(t *testing.T) {
	a := NewAwareness(1)
	// clock 0 for an unknown client is ignored, exactly as y-protocols does
	if ch, _ := a.Apply(payload(ent{2, 0, `{"x":1}`})); len(ch) != 0 {
		t.Fatalf("clock 0 accepted: %+v", ch)
	}
	ch, _ := a.Apply(payload(ent{2, 1, `{"x":1}`}))
	if len(ch) != 1 || !ch[0].Added {
		t.Fatalf("first = %+v", ch)
	}
	// same clock, same state: nothing; stale clock: ignored
	if ch, _ := a.Apply(payload(ent{2, 1, `{"x":2}`})); len(ch) != 0 {
		t.Fatalf("same clock accepted: %+v", ch)
	}
	ch, _ = a.Apply(payload(ent{2, 2, `{"x":2}`}))
	if len(ch) != 1 || ch[0].Added || string(ch[0].State) != `{"x":2}` {
		t.Fatalf("update = %+v", ch)
	}
	// identical state with a higher clock is a heartbeat, not a change
	if ch, _ := a.Apply(payload(ent{2, 3, `{"x":2}`})); len(ch) != 0 {
		t.Fatalf("heartbeat reported as change: %+v", ch)
	}
	// removal at the same clock as the last update is accepted when the client is known
	ch, _ = a.Apply(payload(ent{2, 3, `null`}))
	if len(ch) != 1 || !ch[0].Removed {
		t.Fatalf("removal = %+v", ch)
	}
	// and a later state revives it
	ch, _ = a.Apply(payload(ent{2, 4, `{"x":3}`}))
	if len(ch) != 1 || !ch[0].Added {
		t.Fatalf("revive = %+v", ch)
	}
}

func TestOwnStateCannotBeOverwritten(t *testing.T) {
	a := NewAwareness(1)
	if _, err := a.SetLocalState(map[string]string{"role": "hub"}); err != nil {
		t.Fatal(err)
	}
	if ch, _ := a.Apply(payload(ent{1, 99, `{"role":"evil"}`})); len(ch) != 0 {
		t.Fatalf("own id overwritten: %+v", ch)
	}
	if ch, _ := a.Apply(payload(ent{1, 99, `null`})); len(ch) != 0 {
		t.Fatalf("own id removed: %+v", ch)
	}
}

func TestExpireAndRenew(t *testing.T) {
	now := time.Unix(1000, 0)
	a := NewAwareness(1)
	a.now = func() time.Time { return now }
	if _, err := a.SetLocalState(map[string]string{"role": "hub"}); err != nil {
		t.Fatal(err)
	}
	a.Apply(payload(ent{2, 1, `{"x":1}`}))
	if a.Renew() != nil {
		t.Fatal("renewed too early")
	}
	now = now.Add(RenewInterval + time.Second)
	if a.Renew() == nil {
		t.Fatal("did not renew after interval")
	}
	now = now.Add(OutdatedTimeout)
	ch := a.Expire()
	if len(ch) != 1 || ch[0].ClientID != 2 || !ch[0].Removed {
		t.Fatalf("expire = %+v", ch)
	}
	if a.Expire() != nil {
		t.Fatal("expired twice")
	}
}

func TestApplyBoundsAndGarbage(t *testing.T) {
	a := NewAwareness(1)
	if _, err := a.Apply([]byte{0xff, 0xff, 0xff, 0xff, 0x0f}); err == nil {
		t.Error("huge count accepted")
	}
	if _, err := a.Apply([]byte{1, 2, 1, 3, 'n', 'o'}); err == nil {
		t.Error("truncated entry accepted")
	}
	// invalid JSON state is skipped, not stored
	if ch, _ := a.Apply(payload(ent{2, 1, `{nope`})); len(ch) != 0 {
		t.Errorf("invalid json stored: %+v", ch)
	}
	// client ids above 32 bits are not Yjs clients
	if ch, _ := a.Apply(payload(ent{1 << 40, 1, `{}`})); len(ch) != 0 {
		t.Errorf("64-bit client id stored: %+v", ch)
	}
	// the number of remote clients is capped
	for i := 0; i < MaxClients+50; i++ {
		a.Apply(payload(ent{uint64(1000 + i), 1, `{}`}))
	}
	if n := len(a.liveRemoteLocked()); n != MaxClients {
		t.Errorf("remote clients = %d, want cap %d", n, MaxClients)
	}
	big, _ := json.Marshal(map[string]string{"k": string(bytes.Repeat([]byte("a"), MaxStateBytes))})
	if _, err := a.SetLocalState(json.RawMessage(big)); err == nil {
		t.Error("oversized local state accepted")
	}
}

func TestClassify(t *testing.T) {
	c, err := Classify(SyncStep1Message())
	if err != nil || c.Type != MsgSync || c.Sync != SyncStep1 {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := Classify(nil); err == nil {
		t.Error("empty message accepted")
	}
	if _, err := Classify(bytes.Repeat([]byte{0}, MaxMessageBytes+1)); err == nil {
		t.Error("oversized message accepted")
	}
}

func FuzzApply(f *testing.F) {
	f.Add(payload(ent{2, 1, `{"x":1}`}))
	f.Fuzz(func(t *testing.T, b []byte) {
		a := NewAwareness(1)
		_, _ = a.Apply(b)
		_, _ = Classify(b)
	})
}
