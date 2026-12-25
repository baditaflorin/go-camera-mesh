package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/server"
	"github.com/baditaflorin/go-camera-mesh/internal/store"
)

// runServe is `camhub serve`: the web service described in SERVER.md.
func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	domain := fs.String("domain", env("CAMHUB_DOMAIN", ""), "the domain that points at this machine; camhub gets its own HTTPS certificate (ports 80 and 443 must reach it)")
	email := fs.String("email", env("CAMHUB_EMAIL", ""), "optional contact address for the certificate authority")
	data := fs.String("data", env("CAMHUB_DATA", "camhub-data"), "directory for accounts, phones and logs (created private)")
	httpsAddr := fs.String("https-addr", env("CAMHUB_HTTPS_ADDR", ":443"), "address for HTTPS")
	httpAddr := fs.String("http-addr", env("CAMHUB_HTTP_ADDR", ":80"), "address for HTTP (certificate challenge and redirect)")
	listen := fs.String("listen", "", "plain HTTP on this address: for testing on your own machine (no -domain), or, with -domain, behind a reverse proxy (nginx, Caddy) that does the HTTPS")
	alertAfter := fs.Duration("alert-after", time.Minute, "raise camera_lost when a camera that was watching has been quiet this long")
	actionsPrivate := fs.Bool("actions-allow-private", env("CAMHUB_ACTIONS_ALLOW_PRIVATE", "") == "1", "let alert rules call http and addresses on private networks (camhub at home, next to Home Assistant)")
	var pushHosts multi
	fs.Var(&pushHosts, "push-host", "extra push service (host or host:port) notifications may be sent to, besides Google, Apple, Mozilla and Windows (repeatable)")
	proxies := fs.String("trusted-proxy", env("CAMHUB_TRUSTED_PROXY", "127.0.0.1,::1"), "behind a proxy (-domain with -listen): addresses or CIDRs whose X-Forwarded-For is believed")
	webhook := fs.String("webhook", env("CAMHUB_WEBHOOK", ""), "POST matching events as JSON to this https URL")
	secret := fs.String("webhook-secret", env("CAMHUB_WEBHOOK_SECRET", ""), "sign every webhook post (prefer the CAMHUB_WEBHOOK_SECRET variable)")
	execCmd := fs.String("exec", env("CAMHUB_EXEC", ""), "run this shell command for every matching event (needs -allow-exec)")
	allowExec := fs.Bool("allow-exec", false, "allow -exec on a service that is reachable from the internet")
	execTimeout := fs.Duration("exec-timeout", 30*time.Second, "stop an -exec command that runs longer than this")
	var only multi
	fs.Var(&only, "only", "filter for -webhook and -exec: TYPE or TYPE:STATE (repeatable)")
	ownerLink := fs.Bool("owner-link", false, "print a one-time link that adds another owner (to get back in if the password is lost)")
	verbose := fs.Bool("v", false, "debug logging")
	_ = fs.Parse(args)

	if *domain == "" && *listen == "" {
		return errors.New("give -domain cams.example.org (the real service) or -listen 127.0.0.1:8080 (testing on this machine)")
	}
	if *domain != "" && (strings.ContainsAny(*domain, "/: ") || !strings.Contains(*domain, ".")) {
		return errors.New("-domain must be a bare host name like cams.example.org")
	}
	var trusted []netip.Prefix
	if *domain != "" && *listen != "" {
		for _, f := range strings.Split(*proxies, ",") {
			f = strings.TrimSpace(f)
			if f == "" {
				continue
			}
			p, err := netip.ParsePrefix(f)
			if err != nil {
				a, err2 := netip.ParseAddr(f)
				if err2 != nil {
					return fmt.Errorf("-trusted-proxy: %q is not an address or CIDR", f)
				}
				p = netip.PrefixFrom(a, a.BitLen())
			}
			trusted = append(trusted, p)
		}
	}
	if *domain == "" && !isLoopback(*listen) {
		return errors.New("-listen without -domain is plain HTTP and only allowed on a loopback address; use -domain for anything reachable from other machines")
	}
	if *execCmd != "" && !*allowExec {
		return errors.New("-exec runs commands on this machine for events from the network; add -allow-exec if you really want that")
	}
	if *webhook != "" && *domain != "" && *secret == "" {
		return errors.New("-webhook on a public service must be signed: add -webhook-secret (or CAMHUB_WEBHOOK_SECRET)")
	}
	if *secret != "" && *webhook == "" {
		return errors.New("-webhook-secret needs -webhook")
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	srv, err := server.New(server.Config{Domain: *domain, Email: *email, HTTPAddr: *httpAddr, HTTPSAddr: *httpsAddr,
		Listen: *listen, TrustedProxies: trusted, AlertAfter: *alertAfter, PushHosts: pushHosts, ActionsAllowPrivate: *actionsPrivate, DataDir: *data, Version: version, Log: log})
	if err != nil {
		return err
	}
	var wh *webhookSink
	if *webhook != "" {
		if *domain != "" && !strings.HasPrefix(*webhook, "https://") {
			return errors.New("-webhook must be an https URL on a service that is reachable from the internet")
		}
		if wh, err = newWebhook(*webhook, only, log); err != nil {
			return err
		}
		wh.secret = *secret
	}
	var ex *execSink
	if *execCmd != "" {
		if ex, err = newExecSink(*execCmd, *execTimeout, only, log); err != nil {
			return err
		}
	}

	base := "https://" + *domain
	if *domain == "" {
		base = "http://" + *listen
	}
	if *listen != "" && *domain != "" {
		fmt.Fprintf(os.Stderr, "Behind a reverse proxy: plain HTTP on %s; the proxy must serve https://%s, pass Host, and set X-Forwarded-For to $remote_addr (see deploy/nginx.conf).\n", *listen, *domain)
	}
	if !srv.Store.HasUsers() {
		tok, _, err := srv.Store.NewInvite(store.KindSetup, "", "", nil, "")
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "\nNo account yet. Open this link to set up the owner account (works once, for 30 minutes):\n\n  %s/setup#%s\n\n", base, tok)
	}
	if *ownerLink {
		tok, _, err := srv.Store.NewInvite(store.KindUser, "", store.Owner, nil, "")
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "\nOne-time link that adds an owner (works once, for 24 hours):\n\n  %s/join#%s\n\n", base, tok)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if wh != nil {
		wh.start(ctx, srv.Bus)
	}
	if ex != nil {
		ex.start(ctx, srv.Bus)
	}
	fmt.Fprintf(os.Stderr, "camhub %s serving %s\n", version, base)
	return srv.Run(ctx)
}
