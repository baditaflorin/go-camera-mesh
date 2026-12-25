package server

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"image/jpeg"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"
)

// Photos are kept only when a rule asks for them: one small picture per alert, for a week. The server
// accepts a picture only from the phone it just asked, once.

const (
	maxPhotoBytes = 150 << 10
	maxPhotoSide  = 1280
	maxPhotos     = 200
	photoKeep     = 7 * 24 * time.Hour
	photoAsked    = 30 * time.Second // a picture that takes longer is not wanted any more
)

var photoIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

type photoWanted struct {
	camera  string
	until   time.Time
	arrived chan struct{}
}

type photos struct {
	mu     sync.Mutex
	dir    string
	wanted map[string]photoWanted
}

func openPhotos(dir string) *photos {
	return &photos{dir: filepath.Join(dir, "photos"), wanted: map[string]photoWanted{}}
}

// expect makes the id of a picture the camera is about to be asked for.
func (p *photos) expect(camera string, now time.Time) (string, <-chan struct{}) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	id := hex.EncodeToString(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, w := range p.wanted {
		if now.After(w.until) {
			delete(p.wanted, k)
		}
	}
	ch := make(chan struct{})
	p.wanted[id] = photoWanted{camera: camera, until: now.Add(photoAsked), arrived: ch}
	return id, ch
}

// save stores a picture a phone sent, if it is the one that was asked of it and really is a small JPEG.
func (p *photos) save(camera, id, b64 string, now time.Time) error {
	p.mu.Lock()
	w, ok := p.wanted[id]
	if ok && w.camera == camera {
		delete(p.wanted, id) // once, whatever it turns out to be
	}
	p.mu.Unlock()
	if !ok || w.camera != camera || now.After(w.until) {
		return errors.New("no picture was asked for")
	}
	if len(b64) > base64.StdEncoding.EncodedLen(maxPhotoBytes) {
		return errors.New("picture too large")
	}
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return err
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width > maxPhotoSide || cfg.Height > maxPhotoSide {
		return errors.New("not a small JPEG")
	}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(p.dir, id+".jpg"), b, 0o600); err != nil {
		return err
	}
	close(w.arrived)
	p.prune(now)
	return nil
}

type photoFile struct {
	path string
	when time.Time
}

func (p *photos) files() []photoFile {
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		return nil
	}
	var out []photoFile
	for _, e := range entries {
		if i, err := e.Info(); err == nil && !e.IsDir() {
			out = append(out, photoFile{filepath.Join(p.dir, e.Name()), i.ModTime()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].when.After(out[j].when) })
	return out
}

// prune keeps the newest few, and nothing older than a week.
func (p *photos) prune(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, f := range p.files() {
		if i >= maxPhotos || now.Sub(f.when) > photoKeep {
			_ = os.Remove(f.path)
		}
	}
}

func (p *photos) read(id string) ([]byte, bool) {
	if !photoIDRe.MatchString(id) {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(p.dir, id+".jpg"))
	return b, err == nil
}

func (p *photos) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.files())
}

func (p *photos) removeAll() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, f := range p.files() {
		if err := os.Remove(f.path); err != nil {
			return err
		}
	}
	return nil
}
