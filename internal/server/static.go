package server

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

//go:embed web/dashboard
var dashboardEmbed embed.FS

//go:embed all:web/node
var nodeEmbed embed.FS

func embeddedDashboard() fs.FS {
	sub, err := fs.Sub(dashboardEmbed, "web/dashboard")
	if err != nil {
		panic(err)
	}
	return sub
}

func embeddedPage() fs.FS {
	sub, err := fs.Sub(nodeEmbed, "web/node")
	if err != nil {
		panic(err)
	}
	return sub
}

// serveFile sends one file from fsys (never a directory) with caching that suits it.
func serveFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) {
	f, err := fsys.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	rs, ok := f.(readSeeker)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(name, "assets/") || strings.HasPrefix(name, "mediapipe/") || strings.HasPrefix(name, "models/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if strings.HasSuffix(name, ".webmanifest") { // not in every system's type table
		w.Header().Set("Content-Type", "application/manifest+json")
	}
	http.ServeContent(w, r, path.Base(name), fi.ModTime(), rs)
}

type readSeeker interface {
	Read([]byte) (int, error)
	Seek(int64, int) (int64, error)
}

// pageHandler serves the camera page under PagePath, with the server-mode marker in index.html.
func (s *Server) pageHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, PagePath)
		if name == "" || name == "index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(s.pageHTML))
			return
		}
		if strings.HasSuffix(name, ".map") || strings.Contains(name, "..") {
			http.NotFound(w, r)
			return
		}
		serveFile(w, r, s.cfg.PageFS, path.Clean(name))
	})
}

// dashViews are the dashboard's deep links, one per view (app.js has the same list).
var dashViews = map[string]bool{"/cameras": true, "/events": true, "/settings": true, "/people": true, "/tokens": true, "/activity": true, "/alerts": true, "/actions": true}

// cameraView is one camera's or one alert's own address, or the one for adding one.
var cameraView = regexp.MustCompile(`^/(cameras|alerts)/[A-Za-z0-9_-]{1,64}$`)

// dashFiles are what the dashboard loads besides its page: script, style, and what a phone needs to install
// it and show notifications.
var dashFiles = map[string]bool{"/app.js": true, "/alerts.js": true, "/app.css": true, "/sw.js": true, "/app.webmanifest": true, "/icon-192.png": true, "/icon-512.png": true}

// dashHandler serves the dashboard: one page for /, /setup, /join and each view's own address, plus its
// script and style.
func (s *Server) dashHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch p := r.URL.Path; {
		case p == "/" || p == "/setup" || p == "/join" || dashViews[p] || cameraView.MatchString(p):
			serveFile(w, r, s.cfg.DashFS, "index.html")
		case dashFiles[p]:
			serveFile(w, r, s.cfg.DashFS, strings.TrimPrefix(r.URL.Path, "/"))
		default:
			http.NotFound(w, r)
		}
	})
}
