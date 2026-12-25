package server

import (
	"context"
	"math"
	"strings"

	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

// What a phone is told to run is put together from three places, so nobody has to think about it:
// what the owner chose for the camera, whatever the alert rules need in order to work, and the areas
// drawn on the phone. "That was wrong" makes the matching check stricter.

const maxChecks = 16

// thingOf is the word a rule uses for what a check notices; "" for checks no rule is about.
func thingOf(c protocol.Check) string {
	name, _ := c.Params["name"].(string)
	switch c.Type {
	case protocol.TypePersonPresence, protocol.TypePersonCount:
		return "person"
	case protocol.TypeMotion:
		return "motion"
	case protocol.TypeObject:
		l, _ := c.Params["label"].(string)
		return l
	case protocol.TypeZone:
		return "area:" + name
	case protocol.TypeLineCrossing:
		return "line:" + name
	}
	return ""
}

func checkFor(thing string) (protocol.Check, bool) {
	switch {
	case thing == "person":
		return protocol.Check{ID: "presence", Type: protocol.TypePersonPresence}, true
	case thing == "motion":
		return protocol.Check{ID: "motion", Type: protocol.TypeMotion}, true
	case strings.Contains(thing, ":"):
		return protocol.Check{}, false // an area or line exists only once drawn
	}
	return protocol.Check{ID: thing, Type: protocol.TypeObject, Params: map[string]any{"label": thing}}, true
}

// compose builds the checks for one camera.
func compose(d store.Device, rules []store.Rule) (out []protocol.Check, photos bool) {
	ids, things := map[string]bool{}, map[string]bool{}
	add := func(c protocol.Check) {
		if len(out) >= maxChecks {
			return
		}
		for base, n := c.ID, 2; ids[c.ID]; n++ {
			c.ID = base + "-" + string(rune('0'+n%10))
		}
		ids[c.ID], things[thingOf(c)] = true, true
		out = append(out, c)
	}
	base := d.Checks
	if len(base) == 0 {
		base = []protocol.Check{{ID: "presence", Type: protocol.TypePersonPresence}}
	}
	for _, c := range base {
		add(c)
	}
	for _, c := range d.Areas {
		add(c)
	}
	for _, r := range rules {
		if r.Off || (r.CameraID != "" && r.CameraID != d.ID) {
			continue
		}
		photos = photos || r.Photo
		if c, ok := checkFor(r.Thing); ok && !things[r.Thing] {
			add(c)
		}
	}
	for i, c := range out {
		n := d.Strict[thingOf(c)]
		if n == 0 {
			continue
		}
		p := map[string]any{}
		for k, v := range c.Params {
			p[k] = v
		}
		if c.Type == protocol.TypeMotion {
			v, ok := p["threshold"].(float64)
			if !ok {
				v = 0.02
			}
			p["threshold"] = math.Round(math.Min(v*math.Pow(1.6, float64(n)), 0.3)*10000) / 10000
		} else {
			v, ok := p["minConfidence"].(float64)
			if !ok {
				v = 0.5
			}
			p["minConfidence"] = math.Round(math.Min(v+0.07*float64(n), 0.85)*100) / 100
		}
		out[i].Params = p
	}
	return out, photos
}

// recompose works out what a camera's phone should run and tells a connected phone when it changed
// (or always, when the owner just asked for something and expects to be told it arrived).
func (s *Server) recompose(id string, always bool) *store.Device {
	s.composeMu.Lock() // two changes at once must not leave the older answer in the store
	defer s.composeMu.Unlock()
	d, ok := s.Store.Device(id)
	if !ok {
		return nil
	}
	checks, photos := compose(*d, s.Store.Rules())
	d, changed, err := s.Store.SetSent(id, checks, photos)
	if err != nil {
		s.log.Warn("could not save what a camera should watch", "err", err)
		return nil
	}
	if changed || always {
		if c := s.conn(id); c != nil {
			msg := assignment("assign", d)
			go func() { _ = c.send(context.Background(), msg) }()
		}
	}
	return d
}

func (s *Server) recomposeAll() {
	for _, d := range s.Store.Devices() {
		s.recompose(d.ID, false)
	}
}

// assignment is what a phone is told, at hello and whenever it changes.
func assignment(t string, d *store.Device) map[string]any {
	return map[string]any{"t": t, "name": d.Name, "rev": d.Rev, "checks": checksOrEmpty(d.Sent), "photos": d.Photos}
}
