package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

// formatEnvelope renders one hub envelope as a line a person can read, or "" to skip it.
func formatEnvelope(e hub.Envelope) string {
	ts := time.UnixMilli(e.T).Format("15:04:05")
	dev := e.Device
	switch e.Type {
	case hub.TypeDeviceOnline:
		var names []string
		for _, c := range e.Checks {
			names = append(names, checkName(c))
		}
		line := fmt.Sprintf("%s  %s: connected, camera %s", ts, dev, statusText(e.Status, e.Detail))
		if len(names) > 0 {
			line += " (watching for " + strings.Join(names, ", ") + ")"
		}
		return line
	case hub.TypeDeviceStatus:
		return fmt.Sprintf("%s  %s: camera %s", ts, dev, statusText(e.Status, e.Detail))
	case hub.TypeDeviceOffline:
		return fmt.Sprintf("%s  %s: disconnected", ts, dev)
	case hub.TypeEvent:
		if e.Event == nil {
			return ""
		}
		return fmt.Sprintf("%s  %s: %s", ts, dev, describeEvent(e))
	}
	return ""
}

func checkName(c protocol.Check) string {
	if c.Type == protocol.TypeObject {
		if l, ok := c.Params["label"].(string); ok {
			return "a " + l
		}
	}
	return strings.ReplaceAll(c.Type, "_", " ")
}

func statusText(status, detail string) string {
	s := map[string]string{
		"idle":      "not started yet (tap Start camera on the device)",
		"loading":   "starting",
		"running":   "running",
		"no_camera": "unavailable",
		"denied":    "was denied",
		"error":     "failed",
	}[status]
	if s == "" {
		s = status
	}
	if detail != "" && status != "running" {
		s += " - " + detail
	}
	return s
}

func describeEvent(e hub.Envelope) string {
	ev := e.Event
	n := 0
	if ev.Count != nil {
		n = *ev.Count
	}
	conf := ""
	if ev.Conf > 0 {
		conf = fmt.Sprintf(", %d%%", int(ev.Conf*100+0.5))
	}
	switch ev.Type {
	case protocol.TypePersonPresence:
		if ev.State == "present" {
			return fmt.Sprintf("PERSON seen (%s%s)", plural(n, "person", "people"), conf)
		}
		return "person gone"
	case protocol.TypePersonCount:
		return fmt.Sprintf("%s in view", plural(n, "person", "people"))
	case protocol.TypeMotion:
		if ev.State == "present" {
			return "MOTION"
		}
		return "motion stopped"
	case protocol.TypeObject:
		l := e.Label
		if l == "" {
			l = "object"
		}
		if ev.State == "present" {
			return fmt.Sprintf("%s seen%s", strings.ToUpper(l), conf)
		}
		return l + " gone"
	}
	return ev.Type + " " + ev.State
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
