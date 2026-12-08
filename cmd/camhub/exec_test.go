package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func ev(device, typ, state string, id string) hub.Envelope {
	n := 1
	return hub.Envelope{Type: hub.TypeEvent, T: 1700000000000, Device: device, Label: "door",
		Event: &protocol.Event{ID: id, T: 1, Check: "c1", Type: typ, State: state, Count: &n, Conf: 0.9}}
}

func TestEventFilter(t *testing.T) {
	f, err := newEventFilter([]string{"person_presence:present", "lights"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		e    hub.Envelope
		want bool
	}{
		{ev("a", "person_presence", "present", "1"), true},
		{ev("a", "person_presence", "absent", "2"), false},
		{ev("a", "lights", "off", "3"), true},
		{ev("a", "motion", "present", "4"), false},
		{hub.Envelope{Type: hub.TypeDeviceOnline}, false},
	}
	for i, c := range cases {
		if got := f.matchEvent(c.e); got != c.want {
			t.Errorf("case %d: got %v", i, got)
		}
	}
	if all, _ := newEventFilter(nil); !all.matchEvent(ev("a", "motion", "present", "5")) {
		t.Error("empty filter must match every event")
	}
	if _, err := newEventFilter([]string{"bogus"}); err == nil {
		t.Error("unknown type accepted")
	}
}

func TestEnvForAndHostileValues(t *testing.T) {
	e := ev("kit$(touch x);chen\n", "zone", "dwell", "k3f9-5")
	ms := int64(4003)
	lvl := 0.55
	e.Event.Ms, e.Event.Level = &ms, &lvl
	e.Label = "`id`"
	got := map[string]string{}
	for _, kv := range envFor(e) {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	want := map[string]string{
		"CAMHUB_DEVICE": "kit__touch x__chen_", "CAMHUB_TYPE": "zone", "CAMHUB_STATE": "dwell",
		"CAMHUB_EVENT": "zone:dwell", "CAMHUB_ID": "k3f9-5", "CAMHUB_LABEL": "_id_",
		"CAMHUB_COUNT": "1", "CAMHUB_MS": "4003", "CAMHUB_LEVEL": "0.55", "CAMHUB_CONF": "0.90",
		"CAMHUB_TIME": "1700000000000",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for k, v := range got {
		if strings.ContainsAny(v, "$`;\n&|<>\"'\\") {
			t.Errorf("%s = %q holds shell syntax", k, v)
		}
	}
}

func newSink(t *testing.T, command string, timeout time.Duration, only ...string) *execSink {
	t.Helper()
	x, err := newExecSink(command, timeout, only, quietLog())
	if err != nil {
		t.Fatal(err)
	}
	x.stdout, x.stderr = io.Discard, io.Discard
	return x
}

func TestExecRunsCommandWithEnvAndStdin(t *testing.T) {
	dir := t.TempDir()
	out, in := filepath.Join(dir, "env"), filepath.Join(dir, "stdin")
	x := newSink(t, `printf '%s|%s|%s' "$CAMHUB_DEVICE" "$CAMHUB_EVENT" "$CAMHUB_COUNT" > `+out+`; cat > `+in, 5*time.Second)
	x.run(context.Background(), ev("porch", "person_presence", "present", "p-1"))
	b, err := os.ReadFile(out)
	if err != nil || string(b) != "porch|person_presence:present|1" {
		t.Fatalf("env output %q, %v", b, err)
	}
	b, _ = os.ReadFile(in)
	var env hub.Envelope
	if err := json.Unmarshal(b, &env); err != nil || env.Event == nil || env.Event.ID != "p-1" {
		t.Fatalf("stdin %q, %v", b, err)
	}
}

func TestExecDoesNotInterpretEventData(t *testing.T) {
	dir := t.TempDir()
	pwned := filepath.Join(dir, "pwned")
	x := newSink(t, `echo "$CAMHUB_DEVICE" > `+filepath.Join(dir, "ok"), 5*time.Second)
	x.run(context.Background(), ev("a;touch "+pwned, "motion", "present", "m-1"))
	if _, err := os.Stat(pwned); err == nil {
		t.Fatal("event data was executed")
	}
	if _, err := os.Stat(filepath.Join(dir, "ok")); err != nil {
		t.Fatal("command did not run")
	}
}

func TestExecTimeoutKillsTheCommand(t *testing.T) {
	x := newSink(t, `sleep 30`, 300*time.Millisecond)
	start := time.Now()
	x.run(context.Background(), ev("a", "motion", "present", "m-1"))
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v; the command was not stopped", d)
	}
}

func TestExecSinkFollowsBusInOrderAndFilters(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	x := newSink(t, `echo "$CAMHUB_ID $CAMHUB_EVENT" >> `+log, 5*time.Second, "person_presence:present")
	bus := hub.NewBus()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	x.start(ctx, bus)
	time.Sleep(50 * time.Millisecond)
	bus.Publish(hub.Envelope{Type: hub.TypeDeviceOnline, Device: "a"})
	bus.Publish(ev("a", "person_presence", "present", "e-1"))
	bus.Publish(ev("a", "person_presence", "absent", "e-2"))
	bus.Publish(ev("a", "person_presence", "present", "e-3"))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(log); strings.Count(string(b), "\n") >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, _ := os.ReadFile(log)
	if string(b) != "e-1 person_presence:present\ne-3 person_presence:present\n" {
		t.Fatalf("log = %q", b)
	}
}

func TestNewExecSinkValidation(t *testing.T) {
	if _, err := newExecSink("  ", time.Second, nil, quietLog()); err == nil {
		t.Error("blank command accepted")
	}
	if _, err := newExecSink("true", 0, nil, quietLog()); err == nil {
		t.Error("zero timeout accepted")
	}
	if _, err := newExecSink("true", time.Second, []string{"nope"}, quietLog()); err == nil {
		t.Error("bad -only accepted")
	}
}
