package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

// eventFilter is the -only list: TYPE or TYPE:STATE entries; empty matches every event.
type eventFilter []struct{ typ, state string }

func newEventFilter(only []string) (eventFilter, error) {
	var f eventFilter
	for _, o := range only {
		typ, state, _ := strings.Cut(o, ":")
		if !protocol.ValidType(typ) {
			return nil, fmt.Errorf("-only %q: unknown type", o)
		}
		f = append(f, struct{ typ, state string }{typ, state})
	}
	return f, nil
}

// matchEvent reports whether a camera event passes the filter.
func (f eventFilter) matchEvent(e hub.Envelope) bool {
	if e.Type != hub.TypeEvent || e.Event == nil {
		return false
	}
	if len(f) == 0 {
		return true
	}
	for _, o := range f {
		if e.Event.Type == o.typ && (o.state == "" || e.Event.State == o.state) {
			return true
		}
	}
	return false
}

// execSink runs a shell command for every matching camera event, one at a time, in order.
// The event reaches the command only through environment variables and stdin (JSON),
// never spliced into the command line, so a device cannot inject shell syntax.
type execSink struct {
	command string
	timeout time.Duration
	filter  eventFilter
	log     *slog.Logger
	stdout  io.Writer
	stderr  io.Writer
}

func newExecSink(command string, timeout time.Duration, only []string, log *slog.Logger) (*execSink, error) {
	if strings.TrimSpace(command) == "" {
		return nil, errors.New("-exec needs a command")
	}
	if timeout <= 0 {
		return nil, errors.New("-exec-timeout must be positive")
	}
	f, err := newEventFilter(only)
	if err != nil {
		return nil, err
	}
	return &execSink{command: command, timeout: timeout, filter: f, log: log, stdout: os.Stderr, stderr: os.Stderr}, nil
}

func (x *execSink) start(ctx context.Context, bus *hub.Bus) {
	ch, cancel := bus.Subscribe()
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case e, ok := <-ch:
				if !ok {
					return
				}
				if x.filter.matchEvent(e) {
					x.run(ctx, e)
				}
			}
		}
	}()
}

// run executes the command once for e and waits for it (bounded by the timeout).
func (x *execSink) run(ctx context.Context, e hub.Envelope) {
	body, _ := json.Marshal(e)
	cctx, cancel := context.WithTimeout(ctx, x.timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "/bin/sh", "-c", x.command)
	cmd.Env = append(cleanEnv(os.Environ()), envFor(e)...)
	cmd.Stdin = bytes.NewReader(append(body, '\n'))
	cmd.Stdout, cmd.Stderr = x.stdout, x.stderr
	killGroupOnCancel(cmd)
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if cctx.Err() == context.DeadlineExceeded {
			x.log.Warn("exec timed out", "after", x.timeout, "event", e.Event.Type+":"+e.Event.State)
			return
		}
		if ctx.Err() == nil {
			x.log.Warn("exec failed", "err", err, "event", e.Event.Type+":"+e.Event.State)
		}
	}
}

// safeEnv keeps a remote-supplied string to plain, shell-harmless characters.
func safeEnv(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == ' ', r == '_', r == '-', r == '.', r == ':':
			return r
		}
		return '_'
	}, s)
}

// envFor lists the CAMHUB_* variables a command receives for one event.
func envFor(e hub.Envelope) []string {
	ev := e.Event
	env := []string{
		"CAMHUB_DEVICE=" + safeEnv(e.Device),
		"CAMHUB_TYPE=" + safeEnv(ev.Type),
		"CAMHUB_STATE=" + safeEnv(ev.State),
		"CAMHUB_EVENT=" + safeEnv(ev.Type+":"+ev.State),
		"CAMHUB_CHECK=" + safeEnv(ev.Check),
		"CAMHUB_ID=" + safeEnv(ev.ID),
		"CAMHUB_LABEL=" + safeEnv(e.Label),
		"CAMHUB_TIME=" + strconv.FormatInt(e.T, 10),
		"CAMHUB_CONF=" + strconv.FormatFloat(ev.Conf, 'f', 2, 64),
	}
	if ev.Count != nil {
		env = append(env, "CAMHUB_COUNT="+strconv.Itoa(*ev.Count))
	}
	if ev.Level != nil {
		env = append(env, "CAMHUB_LEVEL="+strconv.FormatFloat(*ev.Level, 'f', 2, 64))
	}
	if ev.Ms != nil {
		env = append(env, "CAMHUB_MS="+strconv.FormatInt(*ev.Ms, 10))
	}
	return env
}

// cleanEnv drops camhub's own secrets from what a command inherits: the command is user-written, but
// there is no reason for it to hold the webhook secret or the room password.
func cleanEnv(in []string) []string {
	out := make([]string, 0, len(in))
	for _, kv := range in {
		if strings.HasPrefix(kv, "CAMHUB_WEBHOOK_SECRET=") || strings.HasPrefix(kv, "CAMHUB_PASSWORD=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
