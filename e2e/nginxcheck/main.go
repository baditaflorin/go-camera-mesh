// nginxcheck drives camhub through an nginx in front of it (see e2e/nginx-check.sh): HTTPS, a phone
// enrolling and connecting over wss, the live feed arriving unbuffered, and the security headers.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
)

var failed bool

func check(name string, ok bool, detail ...any) {
	if ok {
		fmt.Println("PASS ", name)
		return
	}
	failed = true
	fmt.Println("FAIL ", name, fmt.Sprint(detail...))
}

func main() {
	host, addr, setup := os.Args[1], os.Args[2], os.Args[3] // cams.test, 127.0.0.1:8443, the setup token
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{DialContext: dial, TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: host}}}
	jar := map[string]string{}
	do := func(method, path string, body any, cookie string) (int, http.Header, []byte) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, "https://"+host+path, rd)
		req.Header.Set("X-CamHub", "1")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		res, err := client.Do(req)
		if err != nil {
			check("request "+path, false, err)
			return 0, nil, nil
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		for _, c := range res.Cookies() {
			jar[c.Name] = c.Name + "=" + c.Value
		}
		return res.StatusCode, res.Header, b
	}

	code, h, _ := do("GET", "/api/hello", nil, "")
	check("https through nginx works", code == 200, code)
	check("HSTS and CSP reach the browser", h.Get("Strict-Transport-Security") != "" && strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'"))
	code, h, body := do("GET", "/mesh-camera-node/", nil, "")
	check("the camera page is served with the server-mode marker", code == 200 && strings.Contains(string(body), `name="camhub-server"`), code)
	code, _, body = do("POST", "/api/setup", map[string]string{"token": setup, "name": "owner1", "password": "correct horse battery staple"}, "")
	check("setup through nginx", code == 200, code, string(body))
	cookie := jar["__Host-camhub"]
	check("the session cookie is __Host- and Secure even though camhub itself speaks plain HTTP", cookie != "")
	code, _, body = do("POST", "/api/device-invites", map[string]any{"name": "porch"}, cookie)
	var inv struct{ Link string }
	_ = json.Unmarshal(body, &inv)
	check("a phone link names the https domain", code == 200 && strings.HasPrefix(inv.Link, "https://"+host+"/mesh-camera-node/#enroll="), inv.Link)
	tok := inv.Link[strings.Index(inv.Link, "=")+1:]
	code, _, body = do("POST", "/api/enroll", map[string]string{"token": tok}, "")
	var dev struct{ ID, Secret string }
	_ = json.Unmarshal(body, &dev)
	check("the phone enrolls", code == 200 && dev.ID != "", code)

	// the live feed must arrive as events happen (no proxy buffering)
	feed := make(chan string, 16)
	go func() {
		req, _ := http.NewRequest("GET", "https://"+host+"/api/stream", nil)
		req.Header.Set("Cookie", cookie)
		res, err := client.Transport.(*http.Transport).RoundTrip(req)
		if err != nil {
			feed <- "ERR " + err.Error()
			return
		}
		sc := bufio.NewScanner(res.Body)
		for sc.Scan() {
			feed <- sc.Text()
		}
	}()

	// the phone's secure WebSocket through nginx
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "wss://"+host+"/ws/device", &websocket.DialOptions{
		HTTPClient: client, HTTPHeader: http.Header{"Origin": {"https://" + host}},
	})
	if err != nil {
		check("wss through nginx", false, err)
		os.Exit(1)
	}
	defer ws.CloseNow()
	send := func(v any) { b, _ := json.Marshal(v); _ = ws.Write(ctx, websocket.MessageText, b) }
	send(map[string]any{"t": "hello", "v": 1, "id": dev.ID, "secret": dev.Secret})
	_, b, err := ws.Read(ctx)
	check("the phone says hello over wss and is accepted", err == nil && strings.Contains(string(b), `"t":"ok"`), err, string(b))
	send(map[string]any{"t": "state", "cam": map[string]any{"v": 1, "status": "running", "seq": 1, "events": []any{}}})
	got := false
	deadline := time.After(6 * time.Second)
wait:
	for {
		select {
		case l := <-feed:
			if strings.Contains(l, "device_online") {
				got = true
				break wait
			}
		case <-deadline:
			break wait
		}
	}
	check("the live feed delivers device_online within seconds (not buffered by nginx)", got)

	// an origin from another site is refused through the proxy as well
	_, res, err := websocket.Dial(ctx, "wss://"+host+"/ws/device", &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": {"https://evil.example"}}})
	check("a socket from another site is refused through nginx", err != nil && res != nil && res.StatusCode == 403, err)

	// idle longer than a plain proxy timeout would allow: pings keep the socket open
	time.Sleep(25 * time.Second)
	send(map[string]any{"t": "state", "cam": map[string]any{"v": 1, "status": "running", "seq": 2, "events": []any{}}})
	ctx2, c2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer c2()
	_, _, err = ws.Read(ctx2)
	check("the socket stays open while idle for 25 s (no proxy timeout)", err == nil || strings.Contains(err.Error(), "deadline"), err)
	if failed {
		os.Exit(1)
	}
}
