package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

type ctxKey struct{}

// who is a person behind a request: a login (session cookie) or a read-only API token.
type who struct {
	user  *store.User // nil for a token
	token bool
}

func (s *Server) cookieName() string {
	if s.tls() {
		return "__Host-camhub"
	}
	return "camhub"
}

func (s *Server) setSession(w http.ResponseWriter, secret string) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(), Value: secret, Path: "/", HttpOnly: true, Secure: s.tls(),
		SameSite: http.SameSiteStrictMode, MaxAge: int(store.SessionMax / time.Second),
	})
}

func (s *Server) clearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: "", Path: "/", HttpOnly: true, Secure: s.tls(),
		SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

// session returns the logged-in person, if any.
func (s *Server) session(r *http.Request) (*store.User, bool) {
	c, err := r.Cookie(s.cookieName())
	if err != nil {
		return nil, false
	}
	return s.Store.UserForSession(c.Value)
}

// identify finds who is calling: a session, or (when allowToken) a bearer token.
func (s *Server) identify(r *http.Request, allowToken bool) (who, bool) {
	if u, ok := s.session(r); ok {
		return who{user: u}, true
	}
	if allowToken {
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			ip := clientIP(r)
			if _, ok := s.login.take("ip:" + ip); !ok {
				return who{}, false
			}
			if s.Store.AuthToken(tok) {
				s.login.refund("ip:" + ip)
				return who{token: true}, true
			}
		}
	}
	return who{}, false
}

func actorName(w who) string {
	if w.token {
		return "api-token"
	}
	if w.user != nil {
		return w.user.Name
	}
	return "-"
}

// guard checks the caller before h runs. need: "login" (a person), "read" (a person or a token), "owner".
func (s *Server) guard(need string, h func(http.ResponseWriter, *http.Request, who)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := s.identify(r, need == "read")
		if !ok {
			writeErr(w, http.StatusUnauthorized, "log in first")
			return
		}
		if need == "owner" && (c.user == nil || c.user.Role != store.Owner) {
			writeErr(w, http.StatusForbidden, "only an owner can do this")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !s.csrfOK(w, r) {
				return
			}
		}
		h(w, r, c)
	})
}

// open is for routes that need no login but still must not be driven by another website.
func (s *Server) open(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !s.csrfOK(w, r) {
				return
			}
		}
		h(w, r)
	})
}

// csrfOK: a change must carry X-CamHub: 1 (a header a plain cross-site form cannot set) and, when the
// browser sends an Origin, it must be this site. The session cookie is SameSite=Strict as well.
func (s *Server) csrfOK(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-CamHub") != "1" || !originOK(r, s.baseURL(r)) {
		writeErr(w, http.StatusForbidden, "request refused")
		return false
	}
	return true
}
