package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

// An action is an address the owner gave that camhub calls when a rule fires. Because the server does
// the calling, it must not be usable to reach things only the server can reach: unless the operator
// says otherwise, only https to addresses on the public internet, and no redirects.

var errNotPublic = errors.New("that address is not on the public internet")

// notPublic lists what IsGlobalUnicast and IsPrivate let through but still leads inside.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"),
}

func publicAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range notPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// actionURLOK checks an address before it is saved. What the name resolves to is checked again at
// every call.
func (s *Server) actionURLOK(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || len(address) > 1024 {
		return errors.New("that is not a web address")
	}
	if s.cfg.ActionsAllowPrivate {
		if u.Scheme != "http" && u.Scheme != "https" {
			return errors.New("the address must start with http:// or https://")
		}
		return nil
	}
	if u.Scheme != "https" {
		return errors.New("the address must start with https://")
	}
	if a, err := netip.ParseAddr(u.Hostname()); err == nil && !publicAddr(a) {
		return errNotPublic
	}
	if u.Hostname() == "localhost" {
		return errNotPublic
	}
	return nil
}

func (s *Server) actionClient() *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second}
	if !s.cfg.ActionsAllowPrivate {
		// checked at the moment of connecting, so a name that changes its answer cannot slip through
		d.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !publicAddr(ap.Addr()) {
				return errNotPublic
			}
			return nil
		}
	}
	return &http.Client{
		Timeout:       8 * time.Second,
		Transport:     &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 5 * time.Second, DisableKeepAlives: true}, // no proxy
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// callAction posts to an action's address. Errors never repeat the address: it may carry a secret.
func (s *Server) callAction(ctx context.Context, a store.Action, body map[string]any) error {
	if err := s.actionURLOK(a.URL); err != nil {
		return err
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.URL, bytes.NewReader(b))
	if err != nil {
		return errors.New("that is not a web address")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "camhub")
	res, err := s.actions.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if errors.Is(err, errNotPublic) {
			return errNotPublic
		}
		return fmt.Errorf("could not reach it: %w", err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	if res.StatusCode >= 300 {
		return fmt.Errorf("it answered %d", res.StatusCode)
	}
	return nil
}
