// Package hub turns awareness changes into a clean stream of device events:
// who is online, what each camera currently sees, and every edge it reports,
// each delivered once.
package hub

import (
	"encoding/json"
	"sort"
	"sync"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
	"github.com/baditaflorin/go-camera-mesh/internal/yproto"
)

// Envelope types.
const (
	TypeEvent         = "event"
	TypeDeviceOnline  = "device_online"
	TypeDeviceOffline = "device_offline"
	TypeDeviceStatus  = "device_status"
	TypeCameraLost    = "camera_lost"   // camhub serve: a camera that was watching stopped (Detail says why)
	TypeCameraBack    = "camera_back"   // ... and watches again
	TypeBatteryLow    = "battery_low"   // camhub serve: a camera phone is running out and not charging (Detail: "15%")
	TypeAlert         = "alert"         // camhub serve: a rule fired (Detail: what was noticed)
	TypeActionFailed  = "action_failed" // camhub serve: an address a rule calls did not answer (Detail: its name)
)

// Envelope is what consumers (stdout, SSE, webhooks) receive.
type Envelope struct {
	Type     string                     `json:"type"`
	T        int64                      `json:"t"` // hub receive time, ms since epoch
	Device   string                     `json:"device"`
	ClientID uint32                     `json:"client_id"`
	Event    *protocol.Event            `json:"event,omitempty"`
	Status   string                     `json:"status,omitempty"`
	Detail   string                     `json:"detail,omitempty"` // why a camera is denied or failed
	Label    string                     `json:"label,omitempty"`  // object label, or the name of a zone or line
	Checks   []protocol.Check           `json:"checks,omitempty"`
	State    map[string]json.RawMessage `json:"state,omitempty"`
	Photo    string                     `json:"photo,omitempty"`  // alert: the id of its picture, under /api/photos/
	Notify   bool                       `json:"notify,omitempty"` // alert: people are to be told
}

// DeviceInfo is the current picture of one online device.
type DeviceInfo struct {
	Name     string                     `json:"name"`
	ClientID uint32                     `json:"client_id"`
	Status   string                     `json:"status"`
	Caps     []string                   `json:"caps,omitempty"`
	Checks   []protocol.Check           `json:"checks,omitempty"`
	State    map[string]json.RawMessage `json:"state,omitempty"`
	LastSeen int64                      `json:"last_seen"`
	Detail   string                     `json:"detail,omitempty"`
	Health   *protocol.Health           `json:"health,omitempty"`
}

const seenCap = 256 // remembered event ids per device

type device struct {
	info   DeviceInfo
	detail string
	seen   map[string]struct{}
	order  []string
}

func (d *device) remember(id string) bool {
	if _, dup := d.seen[id]; dup {
		return false
	}
	d.seen[id] = struct{}{}
	d.order = append(d.order, id)
	if len(d.order) > seenCap {
		delete(d.seen, d.order[0])
		d.order = d.order[1:]
	}
	return true
}

// Hub tracks devices. It does no I/O; Handle returns what to publish.
type Hub struct {
	mu      sync.Mutex
	now     func() time.Time
	devices map[uint32]*device
}

// New returns an empty hub.
func New() *Hub { return &Hub{now: time.Now, devices: map[uint32]*device{}} }

// Handle consumes one awareness change and returns the envelopes it produces, in order.
// Events already in a device's ring when we first see it are not replayed (the hub did
// not witness them); the device_online envelope carries the current state instead.
func (h *Hub) Handle(ch yproto.Change) []Envelope {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now().UnixMilli()
	dev := h.devices[ch.ClientID]

	if ch.Removed || ch.State == nil {
		if dev == nil {
			return nil
		}
		delete(h.devices, ch.ClientID)
		return []Envelope{{Type: TypeDeviceOffline, T: now, Device: dev.info.Name, ClientID: ch.ClientID}}
	}
	st, ok := protocol.ParseDevice(ch.State)
	if !ok {
		if dev == nil {
			return nil
		}
		delete(h.devices, ch.ClientID) // it stopped being a camera node
		return []Envelope{{Type: TypeDeviceOffline, T: now, Device: dev.info.Name, ClientID: ch.ClientID}}
	}

	info := DeviceInfo{Name: st.Name, ClientID: ch.ClientID, Status: st.Status, Caps: st.Caps,
		Checks: st.Checks, State: st.State, LastSeen: now, Detail: st.Detail, Health: st.Health}
	if dev == nil {
		dev = &device{seen: map[string]struct{}{}}
		for _, e := range st.Events {
			dev.remember(e.ID)
		}
		dev.info, dev.detail = info, st.Detail
		h.devices[ch.ClientID] = dev
		return []Envelope{{Type: TypeDeviceOnline, T: now, Device: st.Name, ClientID: ch.ClientID,
			Status: st.Status, Detail: st.Detail, Checks: st.Checks, State: st.State}}
	}

	var out []Envelope
	if st.Status != dev.info.Status || st.Detail != dev.detail {
		out = append(out, Envelope{Type: TypeDeviceStatus, T: now, Device: st.Name, ClientID: ch.ClientID, Status: st.Status, Detail: st.Detail})
	}
	labels := map[string]string{}
	for _, c := range st.Checks {
		switch c.Type {
		case protocol.TypeObject:
			if l, ok := c.Params["label"].(string); ok {
				labels[c.ID] = l
			}
		case protocol.TypeZone, protocol.TypeLineCrossing: // the label of a zone or line is its name
			if n, ok := c.Params["name"].(string); ok {
				labels[c.ID] = n
			}
		}
	}
	for i := range st.Events {
		e := st.Events[i]
		if dev.remember(e.ID) {
			out = append(out, Envelope{Type: TypeEvent, T: now, Device: st.Name, ClientID: ch.ClientID, Event: &e, Label: labels[e.Check]})
		}
	}
	dev.info, dev.detail = info, st.Detail
	return out
}

// Rename changes what a connected device is called. It is the same camera: nothing is announced.
func (h *Hub) Rename(clientID uint32, name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if d := h.devices[clientID]; d != nil {
		d.info.Name = name
	}
}

// Forget drops a device without announcing that it went offline (it was replaced by a newer connection).
func (h *Hub) Forget(clientID uint32) {
	h.mu.Lock()
	delete(h.devices, clientID)
	h.mu.Unlock()
}

// Devices lists the online devices, sorted by name.
func (h *Hub) Devices() []DeviceInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]DeviceInfo, 0, len(h.devices))
	for _, d := range h.devices {
		out = append(out, d.info)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ClientID < out[j].ClientID
	})
	return out
}

// Bus fans envelopes out to subscribers. A subscriber that cannot keep up loses
// its oldest-unread envelopes rather than stalling the mesh.
type Bus struct {
	mu   sync.Mutex
	subs map[chan Envelope]struct{}
}

// NewBus returns an empty bus.
func NewBus() *Bus { return &Bus{subs: map[chan Envelope]struct{}{}} }

// Subscribe returns a channel of envelopes and a function that ends the subscription.
func (b *Bus) Subscribe() (<-chan Envelope, func()) {
	ch := make(chan Envelope, 256)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}

// Publish delivers e to every subscriber without blocking.
func (b *Bus) Publish(e Envelope) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- e:
		default:
			select { // full: drop the oldest, keep the newest
			case <-ch:
			default:
			}
			select {
			case ch <- e:
			default:
			}
		}
	}
}
