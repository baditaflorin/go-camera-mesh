// Package yproto implements the y-webrtc message framing and the y-protocols
// awareness CRDT. It deliberately does not implement the Yjs document: the
// camera mesh carries everything in awareness, so incoming document updates
// are acknowledged and ignored.
package yproto

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/lib0"
)

// Top-level message types (y-webrtc).
const (
	MsgSync           = 0
	MsgAwareness      = 1
	MsgQueryAwareness = 3
)

// Sync sub-types (y-protocols/sync).
const (
	SyncStep1  = 0
	SyncStep2  = 1
	SyncUpdate = 2
)

// Limits protect the hub from a peer that sends oversized or endless input.
const (
	MaxMessageBytes = 1 << 20
	MaxStateBytes   = 64 << 10
	MaxClients      = 256 // remote awareness entries kept at once
	maxUpdateItems  = 1024
)

// Timings from y-protocols/awareness.
const (
	OutdatedTimeout = 30 * time.Second
	RenewInterval   = OutdatedTimeout / 2
)

// EmptyStateVector is a Yjs state vector with no clients.
var emptyStateVector = []byte{0}

// emptyUpdate is a Yjs update with no structs and an empty delete set.
var emptyUpdate = []byte{0, 0}

// SyncStep1Message asks the remote for everything we lack: we have nothing.
func SyncStep1Message() []byte {
	var e lib0.Encoder
	e.WriteVarUint(MsgSync)
	e.WriteVarUint(SyncStep1)
	e.WriteVarUint8Array(emptyStateVector)
	return e.Bytes()
}

// SyncStep2EmptyMessage answers a step 1: we hold no document content.
func SyncStep2EmptyMessage() []byte {
	var e lib0.Encoder
	e.WriteVarUint(MsgSync)
	e.WriteVarUint(SyncStep2)
	e.WriteVarUint8Array(emptyUpdate)
	return e.Bytes()
}

// QueryAwarenessMessage asks the remote to send every awareness state it knows.
func QueryAwarenessMessage() []byte {
	var e lib0.Encoder
	e.WriteVarUint(MsgQueryAwareness)
	return e.Bytes()
}

// Change is one awareness state that was added, updated or removed.
type Change struct {
	ClientID uint32
	// State is the JSON object the peer published; nil means the peer removed itself or timed out.
	State   json.RawMessage
	Removed bool
	Added   bool
}

type entry struct {
	clock   uint64
	state   json.RawMessage // nil: removed
	updated time.Time
}

// Awareness is the y-protocols awareness map for one room, with one local state.
type Awareness struct {
	mu       sync.Mutex
	clientID uint32
	states   map[uint32]*entry
	now      func() time.Time
}

// NewAwareness returns an awareness for the given client id.
func NewAwareness(clientID uint32) *Awareness {
	return &Awareness{clientID: clientID, states: map[uint32]*entry{}, now: time.Now}
}

// ClientID is the id other peers see.
func (a *Awareness) ClientID() uint32 { return a.clientID }

// SetLocalState publishes (or with nil, removes) the local state and returns the
// update message to broadcast to every connection.
func (a *Awareness) SetLocalState(state any) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var raw json.RawMessage
	if state != nil {
		b, err := json.Marshal(state)
		if err != nil {
			return nil, err
		}
		if len(b) > MaxStateBytes {
			return nil, errors.New("yproto: local awareness state too large")
		}
		raw = b
	}
	cur := a.states[a.clientID]
	// y-protocols ignores an entry whose clock is 0 for a client it has not seen
	// (a JS awareness consumes clock 0 on construction), so we start at 1.
	clock := uint64(1)
	if cur != nil {
		clock = cur.clock + 1
	}
	a.states[a.clientID] = &entry{clock: clock, state: raw, updated: a.now()}
	return a.encodeLocked([]uint32{a.clientID}), nil
}

// Renew re-sends the local state with a higher clock if it is older than RenewInterval.
// It returns nil when nothing needs sending.
func (a *Awareness) Renew() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	cur := a.states[a.clientID]
	if cur == nil || cur.state == nil || a.now().Sub(cur.updated) < RenewInterval {
		return nil
	}
	cur.clock++
	cur.updated = a.now()
	return a.encodeLocked([]uint32{a.clientID})
}

// LocalMessage returns the awareness message holding only the local state, or nil if there is none.
func (a *Awareness) LocalMessage() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.states[a.clientID] == nil {
		return nil
	}
	return a.encodeLocked([]uint32{a.clientID})
}

func (a *Awareness) encodeLocked(ids []uint32) []byte {
	var body lib0.Encoder
	n := 0
	for _, id := range ids {
		if a.states[id] != nil {
			n++
		}
	}
	body.WriteVarUint(uint64(n))
	for _, id := range ids {
		e := a.states[id]
		if e == nil {
			continue
		}
		body.WriteVarUint(uint64(id))
		body.WriteVarUint(e.clock)
		if e.state == nil {
			body.WriteVarString("null")
		} else {
			body.WriteVarString(string(e.state))
		}
	}
	var msg lib0.Encoder
	msg.WriteVarUint(MsgAwareness)
	msg.WriteVarUint8Array(body.Bytes())
	return msg.Bytes()
}

// Apply merges an awareness update (the payload after the message type) and returns what changed.
func (a *Awareness) Apply(payload []byte) ([]Change, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := lib0.NewDecoder(payload)
	count, err := d.ReadVarUint()
	if err != nil {
		return nil, err
	}
	if count > maxUpdateItems {
		return nil, fmt.Errorf("yproto: awareness update with %d entries", count)
	}
	var changes []Change
	now := a.now()
	for i := uint64(0); i < count; i++ {
		id64, err := d.ReadVarUint()
		if err != nil {
			return changes, err
		}
		clock, err := d.ReadVarUint()
		if err != nil {
			return changes, err
		}
		js, err := d.ReadVarString(MaxStateBytes)
		if err != nil {
			return changes, err
		}
		if id64 > 0xffffffff {
			continue // not a Yjs client id
		}
		id := uint32(id64)
		var state json.RawMessage
		if js != "null" {
			if !json.Valid([]byte(js)) {
				continue
			}
			state = json.RawMessage(js)
		}
		if id == a.clientID {
			continue // nobody else may overwrite or remove our own state
		}
		cur := a.states[id]
		curClock := uint64(0)
		known := false
		if cur != nil {
			curClock = cur.clock
			known = cur.state != nil
		}
		// Same acceptance rule as y-protocols/awareness applyAwarenessUpdate.
		if !(curClock < clock || (curClock == clock && state == nil && known)) {
			continue
		}
		if state == nil {
			if known {
				a.states[id] = &entry{clock: clock, updated: now}
				changes = append(changes, Change{ClientID: id, Removed: true})
			}
			continue
		}
		if !known && len(a.liveRemoteLocked()) >= MaxClients {
			continue
		}
		prev := ""
		if known {
			prev = string(cur.state)
		}
		a.states[id] = &entry{clock: clock, state: state, updated: now}
		if !known {
			changes = append(changes, Change{ClientID: id, State: state, Added: true})
		} else if prev != string(state) {
			changes = append(changes, Change{ClientID: id, State: state})
		}
	}
	return changes, nil
}

func (a *Awareness) liveRemoteLocked() []uint32 {
	var ids []uint32
	for id, e := range a.states {
		if id != a.clientID && e.state != nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// Expire drops remote states not refreshed within OutdatedTimeout and returns them as removals.
func (a *Awareness) Expire() []Change {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Change
	now := a.now()
	for id, e := range a.states {
		if id == a.clientID {
			continue
		}
		if e.state != nil && now.Sub(e.updated) >= OutdatedTimeout {
			e.state = nil
			e.clock++
			out = append(out, Change{ClientID: id, Removed: true})
		} else if e.state == nil && now.Sub(e.updated) >= 10*OutdatedTimeout {
			delete(a.states, id) // forget tombstones eventually
		}
	}
	return out
}

// Classified is the decoded top-level message.
type Classified struct {
	Type    uint64
	Sync    uint64 // sync sub-type, when Type == MsgSync
	Payload []byte // awareness payload, when Type == MsgAwareness
}

// Classify decodes the framing of one data channel message.
func Classify(msg []byte) (Classified, error) {
	if len(msg) > MaxMessageBytes {
		return Classified{}, lib0.ErrTooLarge
	}
	d := lib0.NewDecoder(msg)
	t, err := d.ReadVarUint()
	if err != nil {
		return Classified{}, err
	}
	c := Classified{Type: t}
	switch t {
	case MsgSync:
		c.Sync, err = d.ReadVarUint()
		if err != nil {
			return c, err
		}
	case MsgAwareness:
		c.Payload, err = d.ReadVarUint8Array(MaxMessageBytes)
		if err != nil {
			return c, err
		}
	}
	return c, nil
}
