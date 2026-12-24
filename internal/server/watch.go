package server

import (
	"context"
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
)

type watcher struct {
	mu    sync.Mutex
	since map[string]time.Time // device id → not watching since
	lost  map[string]bool      // camera_lost was sent
}

func newWatcher() *watcher { return &watcher{since: map[string]time.Time{}, lost: map[string]bool{}} }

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
		reason := blindReason(live[strings.ToLower(d.Name)], now)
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
		if d.Watched && !s.watch.lost[d.ID] && now.Sub(since) >= s.cfg.AlertAfter {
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
		}
	}
}
