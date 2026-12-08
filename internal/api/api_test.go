package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/baditaflorin/go-camera-mesh/internal/hub"
	"github.com/baditaflorin/go-camera-mesh/internal/protocol"
)

func testServer(t *testing.T) (*httptest.Server, *hub.Bus, *[]map[string][]protocol.Check) {
	t.Helper()
	room, _ := protocol.NewRoomID()
	var assigned []map[string][]protocol.Check
	bus := hub.NewBus()
	srv := httptest.NewServer(Handler(Hooks{Hub: hub.New(), Bus: bus, Room: room, PageURL: "https://example.org/app/",
		Assign: func(m map[string][]protocol.Check) error { assigned = append(assigned, m); return nil }, Token: "s3cret"}))
	t.Cleanup(srv.Close)
	return srv, bus, &assigned
}

func do(t *testing.T, method, url, token, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func TestAuthRequired(t *testing.T) {
	srv, _, _ := testServer(t)
	for _, p := range []string{"/devices", "/events", "/invite?name=a"} {
		if res := do(t, "GET", srv.URL+p, "", ""); res.StatusCode != 401 {
			t.Errorf("%s without token = %d", p, res.StatusCode)
		}
		if res := do(t, "GET", srv.URL+p, "wrong", ""); res.StatusCode != 401 {
			t.Errorf("%s wrong token = %d", p, res.StatusCode)
		}
	}
	if res := do(t, "GET", srv.URL+"/healthz", "", ""); res.StatusCode != 200 {
		t.Errorf("healthz = %d", res.StatusCode)
	}
}

func TestInvite(t *testing.T) {
	srv, _, _ := testServer(t)
	res := do(t, "GET", srv.URL+"/invite?name=kitchen&check=person_presence&check=object:label=cat", "s3cret", "")
	var out struct {
		Link   string
		Checks []protocol.Check
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || res.StatusCode != 200 {
		t.Fatalf("status %d, %v", res.StatusCode, err)
	}
	if !strings.HasPrefix(out.Link, "https://example.org/app/#r=") || len(out.Checks) != 2 || out.Checks[1].Params["label"] != "cat" {
		t.Fatalf("%+v", out)
	}
	if res := do(t, "GET", srv.URL+"/invite?name=k&check=telepathy", "s3cret", ""); res.StatusCode != 400 {
		t.Errorf("bad check = %d", res.StatusCode)
	}
	if res := do(t, "GET", srv.URL+"/invite?name=", "s3cret", ""); res.StatusCode != 400 {
		t.Errorf("no name = %d", res.StatusCode)
	}
	qr := do(t, "GET", srv.URL+"/invite?name=kitchen&qr=png", "s3cret", "")
	if qr.StatusCode != 200 || qr.Header.Get("Content-Type") != "image/png" {
		t.Errorf("qr = %d %q", qr.StatusCode, qr.Header.Get("Content-Type"))
	}
}

func TestAssign(t *testing.T) {
	srv, _, assigned := testServer(t)
	ok := `{"kitchen":[{"id":"c1","type":"motion"}]}`
	if res := do(t, "POST", srv.URL+"/assign", "s3cret", ok); res.StatusCode != 200 || len(*assigned) != 1 {
		t.Fatalf("status %d assigned %d", res.StatusCode, len(*assigned))
	}
	for _, bad := range []string{`{}`, `nope`, `{"bad name!":[]}`, `{"k":[{"id":"c1","type":"nope"}]}`, `{"k":[],"extra":1}`} {
		if res := do(t, "POST", srv.URL+"/assign", "s3cret", bad); res.StatusCode != 400 {
			t.Errorf("%s = %d", bad, res.StatusCode)
		}
	}
	if len(*assigned) != 1 {
		t.Errorf("bad input reached the hub: %d", len(*assigned))
	}
}

func TestEventStreamFilters(t *testing.T) {
	srv, bus, _ := testServer(t)
	res := do(t, "GET", srv.URL+"/events?device=kitchen&type=person_presence", "s3cret", "")
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d type %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	r := bufio.NewReader(res.Body)
	r.ReadString('\n') // ": camhub"
	r.ReadString('\n')
	ev := func(dev, typ string) hub.Envelope {
		return hub.Envelope{Type: hub.TypeEvent, Device: dev, Event: &protocol.Event{ID: "x", Type: typ, State: "present"}}
	}
	bus.Publish(ev("porch", protocol.TypePersonPresence)) // wrong device
	bus.Publish(ev("kitchen", protocol.TypeMotion))       // wrong type
	bus.Publish(ev("kitchen", protocol.TypePersonPresence))
	done := make(chan string, 1)
	go func() {
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				done <- ""
				return
			}
			if strings.HasPrefix(l, "data: ") {
				done <- l
				return
			}
		}
	}()
	select {
	case l := <-done:
		if !strings.Contains(l, `"device":"kitchen"`) || !strings.Contains(l, "person_presence") {
			t.Fatalf("got %s", l)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no event")
	}
}

func TestParseChecks(t *testing.T) {
	cs, err := ParseChecks([]string{"person_presence:minConfidence=0.6,absentAfterMs=8000", "object:label=dog"})
	if err != nil || len(cs) != 2 || cs[0].ID != "c1" || cs[0].Params["minConfidence"] != 0.6 || cs[0].Params["absentAfterMs"] != float64(8000) || cs[1].Params["label"] != "dog" {
		t.Fatalf("%+v %v", cs, err)
	}
	for _, bad := range []string{"nope", "object", "motion:x", "motion:=1"} {
		if _, err := ParseChecks([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseSpatialChecks(t *testing.T) {
	cs, err := ParseChecks([]string{
		"zone:name=door,x=0.6,y=0.2,w=0.3,h=0.7,dwellMs=60000",
		"line:name=door,x1=0.5,y1=0,x2=0.5,y2=1,invert=true",
		"entries:name=gate,x1=0,y1=0.5,x2=1,y2=0.5",
		"lights",
		"lights:onAbove=0.4,offBelow=0.2",
	})
	if err != nil || len(cs) != 5 {
		t.Fatalf("%+v %v", cs, err)
	}
	if cs[0].Type != "zone" || cs[0].Params["name"] != "door" || cs[0].Params["dwellMs"] != float64(60000) {
		t.Errorf("zone: %+v", cs[0])
	}
	if cs[1].Type != "line_crossing" || cs[1].Params["invert"] != true || cs[2].Type != "line_crossing" {
		t.Errorf("line: %+v %+v", cs[1], cs[2])
	}
	for _, bad := range []string{"zone", "zone:name=d,x=2,y=0,w=1,h=1", "line:name=d,x1=0,y1=0,x2=0,y2=0", "lights:onAbove=0.1,offBelow=0.5"} {
		if _, err := ParseChecks([]string{bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
