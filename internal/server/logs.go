package server

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
)

const maxLogBytes = 20 << 20 // a log file is moved aside once it passes this size

// Audit is an append-only record of who did what: logins, enrollments, revocations, changes.
type Audit struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
}

// AuditRecord is one line of audit.log.
type AuditRecord struct {
	T      time.Time `json:"t"`
	Actor  string    `json:"actor"`
	Addr   string    `json:"addr"`
	Action string    `json:"action"`
	Target string    `json:"target,omitempty"`
}

func OpenAudit(dir string) *Audit {
	return &Audit{path: filepath.Join(dir, "audit.log"), now: time.Now}
}

// tidy keeps log lines honest: no control characters, bounded length.
func tidy(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120])
	}
	return s
}

func (a *Audit) Log(actor, addr, action, target string) {
	rec := AuditRecord{T: a.now().UTC(), Actor: tidy(actor), Addr: tidy(addr), Action: tidy(action), Target: tidy(target)}
	appendLine(&a.mu, a.path, rec)
}

// Recent returns the last n records, oldest first.
func (a *Audit) Recent(n int) []AuditRecord {
	var out []AuditRecord
	forEachLine(a.path, func(b []byte) {
		var r AuditRecord
		if json.Unmarshal(b, &r) == nil {
			out = append(out, r)
			if len(out) > n {
				out = out[1:]
			}
		}
	})
	return out
}

func appendLine(mu *sync.Mutex, path string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if fi, err := os.Stat(path); err == nil && fi.Size() > maxLogBytes {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

func forEachLine(path string, fn func([]byte)) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		fn(sc.Bytes())
	}
}

// History keeps the most recent envelopes in memory and on disk (events.jsonl).
type History struct {
	mu   sync.Mutex
	path string
	cap  int
	ring []hub.Envelope
	wmu  sync.Mutex
}

func OpenHistory(dir string, capacity int) *History {
	h := &History{path: filepath.Join(dir, "events.jsonl"), cap: capacity}
	forEachLine(h.path, func(b []byte) {
		var e hub.Envelope
		if json.Unmarshal(b, &e) == nil {
			h.push(e)
		}
	})
	return h
}

func (h *History) push(e hub.Envelope) {
	h.ring = append(h.ring, e)
	if len(h.ring) > h.cap {
		h.ring = h.ring[len(h.ring)-h.cap:]
	}
}

// Add records an envelope. The device state snapshot is not kept: history is about what happened.
func (h *History) Add(e hub.Envelope) {
	e.State = nil
	h.mu.Lock()
	h.push(e)
	h.mu.Unlock()
	appendLine(&h.wmu, h.path, e)
}

// Recent returns up to limit envelopes, oldest first.
func (h *History) Recent(limit int) []hub.Envelope {
	h.mu.Lock()
	defer h.mu.Unlock()
	if limit <= 0 || limit > len(h.ring) {
		limit = len(h.ring)
	}
	return append([]hub.Envelope{}, h.ring[len(h.ring)-limit:]...) // never nil: the API sends [] and not null
}
