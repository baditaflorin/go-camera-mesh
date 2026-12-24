// Package protocol holds the camera-mesh data model (see PROTOCOL.md): checks,
// device and hub awareness state, events, and the join link.
package protocol

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"

	"github.com/baditaflorin/go-camera-mesh/internal/secure"
)

// Version is the protocol version carried in every state.
const Version = 1

// Check types a device may be asked to run.
const (
	TypePersonPresence = "person_presence"
	TypePersonCount    = "person_count"
	TypeMotion         = "motion"
	TypeObject         = "object"
	TypeZone           = "zone"
	TypeLineCrossing   = "line_crossing"
	TypeLights         = "lights"
)

// ValidType reports whether t is a check/event type this protocol version knows.
func ValidType(t string) bool {
	switch t {
	case TypePersonPresence, TypePersonCount, TypeMotion, TypeObject, TypeZone, TypeLineCrossing, TypeLights:
		return true
	}
	return false
}

// Check is one thing a device looks for.
type Check struct {
	ID     string         `json:"id"`
	Type   string         `json:"type"`
	Params map[string]any `json:"params,omitempty"`
}

var (
	checkIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
	nameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _-]{0,31}$`)
	labelRe   = regexp.MustCompile(`^[a-z][a-z0-9 ]{0,31}$`)
)

// Validate checks a Check that an operator wrote (a link, an assignment).
func (c Check) Validate() error {
	if !checkIDRe.MatchString(c.ID) {
		return fmt.Errorf("check id %q must be 1-32 letters, digits, '-' or '_'", c.ID)
	}
	if !ValidType(c.Type) {
		return fmt.Errorf("check %q: unknown type %q", c.ID, c.Type)
	}
	if c.Type == TypeObject {
		l, _ := c.Params["label"].(string)
		if !labelRe.MatchString(l) {
			return fmt.Errorf("check %q: object checks need params.label (a COCO label, lower case)", c.ID)
		}
	}
	if err := c.validateParams(); err != nil {
		return err
	}
	if b, err := json.Marshal(c.Params); err != nil || len(b) > 512 {
		return fmt.Errorf("check %q: params too large or not JSON", c.ID)
	}
	return nil
}

// num reads a numeric param (JSON numbers decode as float64).
func num(params map[string]any, key string) (v float64, present bool, err error) {
	raw, ok := params[key]
	if !ok {
		return 0, false, nil
	}
	switch n := raw.(type) {
	case float64:
		v = n
	case int:
		v = float64(n)
	default:
		return 0, true, fmt.Errorf("%s must be a number", key)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, true, fmt.Errorf("%s must be a finite number", key)
	}
	return v, true, nil
}

// numIn requires params[key] to be a number in [lo, hi] (when required, it must be present).
func numIn(params map[string]any, key string, lo, hi float64, required bool) (float64, error) {
	v, ok, err := num(params, key)
	if err != nil {
		return 0, err
	}
	if !ok {
		if required {
			return 0, fmt.Errorf("%s is required", key)
		}
		return 0, nil
	}
	if v < lo || v > hi {
		return 0, fmt.Errorf("%s must be between %g and %g", key, lo, hi)
	}
	return v, nil
}

// validateParams checks the numeric and shape rules of PROTOCOL.md for a check's params.
func (c Check) validateParams() error {
	fail := func(err error) error { return fmt.Errorf("check %q: %w", c.ID, err) }
	for _, k := range []string{"minConfidence"} {
		if _, err := numIn(c.Params, k, 0, 1, false); err != nil {
			return fail(err)
		}
	}
	for _, k := range []string{"presentAfterMs", "absentAfterMs", "stableMs", "dwellMs"} {
		if _, err := numIn(c.Params, k, 0, 3600000, false); err != nil {
			return fail(err)
		}
	}
	if v, ok := c.Params["invert"]; ok {
		if _, isBool := v.(bool); !isBool {
			return fail(errors.New("invert must be true or false"))
		}
	}
	switch c.Type {
	case TypeZone:
		if n, _ := c.Params["name"].(string); !nameRe.MatchString(n) {
			return fail(errors.New("zone needs params.name (1-32 letters, digits, space, '-' or '_')"))
		}
		var v [4]float64
		for i, k := range []string{"x", "y", "w", "h"} {
			f, err := numIn(c.Params, k, 0, 1, true)
			if err != nil {
				return fail(err)
			}
			v[i] = f
		}
		if v[2] <= 0 || v[3] <= 0 {
			return fail(errors.New("zone w and h must be above 0"))
		}
		if v[0]+v[2] > 1+1e-9 || v[1]+v[3] > 1+1e-9 {
			return fail(errors.New("zone must fit inside the frame (x+w and y+h at most 1)"))
		}
	case TypeLineCrossing:
		if n, _ := c.Params["name"].(string); !nameRe.MatchString(n) {
			return fail(errors.New("line_crossing needs params.name (1-32 letters, digits, space, '-' or '_')"))
		}
		var v [4]float64
		for i, k := range []string{"x1", "y1", "x2", "y2"} {
			f, err := numIn(c.Params, k, 0, 1, true)
			if err != nil {
				return fail(err)
			}
			v[i] = f
		}
		if v[0] == v[2] && v[1] == v[3] {
			return fail(errors.New("line_crossing needs two different points"))
		}
	case TypeLights:
		on, err := numIn(c.Params, "onAbove", 0, 1, false)
		if err != nil {
			return fail(err)
		}
		off, err := numIn(c.Params, "offBelow", 0, 1, false)
		if err != nil {
			return fail(err)
		}
		_, hasOn := c.Params["onAbove"]
		_, hasOff := c.Params["offBelow"]
		if hasOn && hasOff && off >= on {
			return fail(errors.New("offBelow must be below onAbove"))
		}
	}
	return nil
}

// ValidateChecks validates a list and rejects duplicate ids.
func ValidateChecks(cs []Check) error {
	if len(cs) > 16 {
		return errors.New("at most 16 checks per device")
	}
	seen := map[string]bool{}
	for _, c := range cs {
		if err := c.Validate(); err != nil {
			return err
		}
		if seen[c.ID] {
			return fmt.Errorf("duplicate check id %q", c.ID)
		}
		seen[c.ID] = true
	}
	return nil
}

// ValidName reports whether n is an acceptable device name.
func ValidName(n string) bool { return nameRe.MatchString(n) }

// Event is one edge reported by a device.
type Event struct {
	ID    string   `json:"id"`
	T     int64    `json:"t"`
	Check string   `json:"check"`
	Type  string   `json:"type"`
	State string   `json:"state"`
	Count *int     `json:"count,omitempty"`
	Conf  float64  `json:"conf,omitempty"`
	Level *float64 `json:"level,omitempty"` // lights: mean brightness 0..1
	Ms    *int64   `json:"ms,omitempty"`    // zone dwell: how long something has stayed
}

// DeviceState is the `cam` awareness field of a camera node.
type DeviceState struct {
	V           int                        `json:"v"`
	Role        string                     `json:"role"`
	Name        string                     `json:"name"`
	Status      string                     `json:"status"`
	Detail      string                     `json:"detail,omitempty"`
	Caps        []string                   `json:"caps,omitempty"`
	Checks      []Check                    `json:"checks,omitempty"`
	Unsupported []string                   `json:"unsupported,omitempty"`
	State       map[string]json.RawMessage `json:"state,omitempty"`
	Seq         int64                      `json:"seq,omitempty"`
	Events      []Event                    `json:"events,omitempty"`
	Health      *Health                    `json:"health,omitempty"`
}

// Health is what a phone on `camhub serve` adds to its state: a heartbeat and, where the browser says, the battery.
type Health struct {
	Beat     int64 `json:"beat,omitempty"`    // changes every 10 s while the page is alive
	Battery  *int  `json:"battery,omitempty"` // percent
	Charging *bool `json:"charging,omitempty"`
}

// HubState is the `cam` awareness field of the Go peer.
type HubState struct {
	V      int                `json:"v"`
	Role   string             `json:"role"`
	Name   string             `json:"name"`
	Rev    int64              `json:"rev"`
	Assign map[string][]Check `json:"assign,omitempty"`
}

// awarenessEnvelope is the part of a peer's awareness JSON we read.
type awarenessEnvelope struct {
	Cam json.RawMessage `json:"cam"`
}

// ParseDevice extracts and sanitises the camera-node state from an awareness
// state. ok is false when the peer is not a (valid) camera node. Everything here
// came from a peer in the room, so lengths and characters are bounded.
func ParseDevice(state json.RawMessage) (d DeviceState, ok bool) {
	var env awarenessEnvelope
	if json.Unmarshal(state, &env) != nil || len(env.Cam) == 0 {
		return d, false
	}
	if json.Unmarshal(env.Cam, &d) != nil || d.Role != "camera" || d.V != Version {
		return DeviceState{}, false
	}
	d.Name = clean(d.Name, 64)
	if d.Name == "" {
		d.Name = "unnamed"
	}
	d.Status = clean(d.Status, 16)
	d.Detail = clean(d.Detail, 120)
	d.Caps = cleanList(d.Caps, 16, 32)
	d.Unsupported = cleanList(d.Unsupported, 16, 32)
	// what a device reports about its checks is shown and forwarded, so it must be as clean as what an
	// operator may assign: drop any check that would not validate (sizes, ids, characters)
	valid := d.Checks[:0]
	for _, c := range d.Checks {
		if len(valid) < 16 && c.Validate() == nil {
			valid = append(valid, c)
		}
	}
	d.Checks = valid
	if len(d.Events) > 32 {
		d.Events = d.Events[len(d.Events)-32:]
	}
	events := d.Events[:0]
	for _, e := range d.Events {
		e.ID = clean(e.ID, 48)
		e.Check = clean(e.Check, 32)
		e.State = clean(e.State, 16)
		if e.ID == "" || !ValidType(e.Type) {
			continue
		}
		if e.Conf < 0 || e.Conf > 1 {
			e.Conf = 0
		}
		if e.Level != nil && (*e.Level < 0 || *e.Level > 1 || math.IsNaN(*e.Level)) {
			e.Level = nil
		}
		if e.Ms != nil && (*e.Ms < 0 || *e.Ms > 7*24*3600*1000) {
			e.Ms = nil
		}
		events = append(events, e)
	}
	d.Events = events
	if h := d.Health; h != nil && h.Battery != nil && (*h.Battery < 0 || *h.Battery > 100) {
		h.Battery = nil
	}
	return d, true
}

// clean drops control characters and truncates to max runes.
func clean(s string, max int) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			continue
		}
		if n++; n > max {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func cleanList(in []string, maxItems, maxLen int) []string {
	var out []string
	for _, s := range in {
		if len(out) == maxItems {
			break
		}
		if c := clean(s, maxLen); c != "" {
			out = append(out, c)
		}
	}
	return out
}

// RoomName is the y-webrtc room name for a mesh-common app and room id.
func RoomName(storagePrefix, roomID string) string { return storagePrefix + ":" + roomID }

// NewRoomID returns a random 128-bit room id. The id is the capability to join.
func NewRoomID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// ValidRoomID reports whether id looks like something NewRoomID made.
func ValidRoomID(id string) bool {
	if len(id) < 16 || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F' || r == '-') {
			return false
		}
	}
	return true
}

// LinkExtra is the `x` payload of a join link.
type LinkExtra struct {
	V      int     `json:"v"`
	Name   string  `json:"name"`
	Checks []Check `json:"checks,omitempty"`
	// Password is the optional room password (PROTOCOL.md, "Room password"). It rides in the
	// fragment, which no server sees, and the page keeps it in its own storage.
	Password string `json:"pw,omitempty"`
}

// MakeLink builds the join link for one device: base is the page URL (no fragment).
// The fragment follows mesh-common's useMeshLink wire format (#r=…&x=…), which never
// reaches a server log.
func MakeLink(base, roomID, name, password string, checks []Check) (string, error) {
	if strings.ContainsAny(base, "#") {
		return "", errors.New("base URL must not contain a fragment")
	}
	if password != "" {
		if err := secure.ValidPassword(password); err != nil {
			return "", err
		}
	}
	if !ValidRoomID(roomID) {
		return "", errors.New("invalid room id")
	}
	if !ValidName(name) {
		return "", fmt.Errorf("device name %q must be 1-32 letters, digits, space, '-' or '_'", name)
	}
	if err := ValidateChecks(checks); err != nil {
		return "", err
	}
	x, err := json.Marshal(LinkExtra{V: Version, Name: name, Checks: checks, Password: password})
	if err != nil {
		return "", err
	}
	return base + "#r=" + encodeURIComponent(roomID) + "&x=" + encodeURIComponent(string(x)), nil
}

// encodeURIComponent matches the JavaScript function of the same name; net/url's
// escapers differ (spaces become '+', '&' and '=' can survive), which would corrupt the fragment.
func encodeURIComponent(s string) string {
	const unreserved = "-_.!~*'()"
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(unreserved, c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
