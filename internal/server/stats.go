package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// stats counts what each camera saw, by the hour, so a day can be added up in any time zone.

const (
	statsKeep  = 31 * 24 * time.Hour
	hourLayout = "2006-01-02T15"
)

type stats struct {
	mu    sync.Mutex
	path  string
	Hours map[string]map[string]map[string]int `json:"hours"` // hour (UTC) → camera id → thing → times
	last  map[string]time.Time                 // camera id + thing → last time it was noticed
}

func openStats(dir string) *stats {
	s := &stats{path: filepath.Join(dir, "stats.json"), last: map[string]time.Time{}}
	if b, err := os.ReadFile(s.path); err == nil {
		_ = json.Unmarshal(b, s) // a damaged count file only loses counts
	}
	if s.Hours == nil {
		s.Hours = map[string]map[string]map[string]int{}
	}
	return s
}

func (s *stats) add(camera, thing string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := camera + " " + thing
	last, seen := s.last[key]
	s.last[key] = now
	if seen && now.Sub(last) < countAgain {
		return
	}
	hour := now.UTC().Format(hourLayout)
	if s.Hours[hour] == nil {
		s.Hours[hour] = map[string]map[string]int{}
		oldest := now.Add(-statsKeep).UTC().Format(hourLayout)
		for h := range s.Hours {
			if h < oldest {
				delete(s.Hours, h)
			}
		}
	}
	if s.Hours[hour][camera] == nil {
		s.Hours[hour][camera] = map[string]int{}
	}
	s.Hours[hour][camera][thing]++
	if b, err := json.Marshal(s); err == nil {
		tmp := s.path + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			_ = os.Rename(tmp, s.path)
		}
	}
}

// day adds up the calendar day that local is in: per camera, and all together.
func (s *stats) day(local time.Time) (byCamera map[string]map[string]int, totals map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	byCamera, totals = map[string]map[string]int{}, map[string]int{}
	want := local.Format("2006-01-02")
	for hour, cameras := range s.Hours {
		t, err := time.Parse(hourLayout, hour)
		if err != nil || t.In(local.Location()).Format("2006-01-02") != want {
			continue
		}
		for camera, things := range cameras {
			if byCamera[camera] == nil {
				byCamera[camera] = map[string]int{}
			}
			for thing, n := range things {
				byCamera[camera][thing] += n
				totals[thing] += n
			}
		}
	}
	return byCamera, totals
}
