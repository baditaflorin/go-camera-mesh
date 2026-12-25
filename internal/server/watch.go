package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

// A camera that was watching and stops is the failure nobody notices. The watcher raises camera_lost
// after AlertAfter of not watching, and camera_back when it watches again. Both go where every other
// envelope goes: the history, the live feed, webhooks and -exec.

const (
	defaultAlertAfter = time.Minute
	staleAfter        = 45 * time.Second // a phone says it is alive every 10 s
	batteryLow        = 20               // percent, while not charging
	batteryOK         = 30               // and back above this before it is worth saying again
)

type watcher struct {
	mu    sync.Mutex
	since map[string]time.Time // device id → not watching since
	lost  map[string]bool      // camera_lost was sent
	low   map[string]bool      // battery_low was sent
}

func newWatcher() *watcher {
	return &watcher{since: map[string]time.Time{}, lost: map[string]bool{}, low: map[string]bool{}}
}

// blindReason says in plain words why a phone is not watching; "" means it is.
func blindReason(info *hub.DeviceInfo, now time.Time) string {
	if info == nil {
		return "the phone is offline"
	}
	switch info.Status {
	case "running":
		// only phones that send a heartbeat can be judged stale: an older page is silent while nothing changes
		if info.Health != nil && info.Health.Beat > 0 && now.UnixMilli()-info.LastSeen > staleAfter.Milliseconds() {
			return "the phone stopped answering"
		}
		return ""
	case "idle":
		return "the camera is stopped"
	case "loading":
		return "the camera is starting"
	case "denied":
		return "the phone refused camera access"
	case "no_camera":
		return "no camera was found"
	default:
		if info.Detail != "" {
			return info.Detail
		}
		return "the camera has a problem"
	}
}

func (s *Server) liveByName() map[string]*hub.DeviceInfo {
	infos := s.Hub.Devices()
	live := make(map[string]*hub.DeviceInfo, len(infos))
	for i := range infos {
		live[strings.ToLower(infos[i].Name)] = &infos[i]
	}
	return live
}

// checkCameras looks at every paired phone once.
func (s *Server) checkCameras(now time.Time) {
	live := s.liveByName()
	devices := s.Store.Devices()
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	present := make(map[string]bool, len(devices))
	for _, d := range devices {
		present[d.ID] = true
		muted := d.MutedUntil > now.UnixMilli() // the owner paused alerts: say nothing new
		info := live[strings.ToLower(d.Name)]
		s.checkBattery(d, info, muted, now)
		reason := blindReason(info, now)
		if reason == "" {
			if !d.Watched {
				if err := s.Store.MarkWatched(d.ID); err != nil {
					s.log.Warn("could not save that a camera has watched", "err", err)
				}
			}
			if s.watch.lost[d.ID] {
				s.alert(hub.TypeCameraBack, d, "", now)
			}
			delete(s.watch.since, d.ID)
			delete(s.watch.lost, d.ID)
			continue
		}
		since, ok := s.watch.since[d.ID]
		if !ok {
			since = now
			s.watch.since[d.ID] = now
		}
		// a phone that never watched (paired a minute ago, say) is not "lost"
		if d.Watched && !muted && !s.watch.lost[d.ID] && now.Sub(since) >= s.cfg.AlertAfter {
			s.watch.lost[d.ID] = true
			s.alert(hub.TypeCameraLost, d, reason, now)
		}
	}
	for id := range s.watch.since { // removed phones
		if !present[id] {
			delete(s.watch.since, id)
			delete(s.watch.lost, id)
		}
	}
	for id := range s.watch.low {
		if !present[id] {
			delete(s.watch.low, id)
		}
	}
}

// checkBattery warns once when a camera phone is running out and nothing is charging it. A phone that does
// not say (Safari has no battery API) is left alone. The caller holds s.watch.mu.
func (s *Server) checkBattery(d store.Device, info *hub.DeviceInfo, muted bool, now time.Time) {
	if info == nil || info.Health == nil || info.Health.Battery == nil || info.Health.Charging == nil {
		return
	}
	level, charging := *info.Health.Battery, *info.Health.Charging
	switch {
	case charging || level >= batteryOK:
		delete(s.watch.low, d.ID)
	case level <= batteryLow && !muted && !s.watch.low[d.ID]:
		s.watch.low[d.ID] = true
		s.alert(hub.TypeBatteryLow, d, fmt.Sprintf("%d%%", level), now)
	}
}

func (s *Server) alert(typ string, d store.Device, reason string, now time.Time) {
	s.log.Info(typ, "device", d.Name, "reason", reason)
	s.Bus.Publish(hub.Envelope{Type: typ, T: now.UnixMilli(), Device: d.Name, Detail: reason})
}

// blindSince is when the phone stopped watching (ms), 0 while it watches.
func (s *Server) blindSince(id string) int64 {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	if t, ok := s.watch.since[id]; ok {
		return t.UnixMilli()
	}
	return 0
}

func (s *Server) runWatcher(ctx context.Context) {
	every := min(max(s.cfg.AlertAfter/4, time.Second), 5*time.Second)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.checkCameras(s.now())
			s.sendSummary(s.now())
		}
	}
}
