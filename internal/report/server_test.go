package report

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"geo-watch/internal/capture"
	"geo-watch/internal/geo"
	"geo-watch/internal/store"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	geoSvc := geo.NewService(nil, dir+"/geo.json", nil)
	st, err := store.Open(store.Options{Dir: dir, Retention: time.Hour, MaxEvents: 10, SnapshotEvery: time.Hour}, geoSvc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.Add(capture.Event{Proto: "tcp", SrcIP: "8.8.8.8", DstIP: "10.0.0.1", DstPort: 22})
	s := &Server{Store: st, Geo: geoSvc, Info: Info{Version: "test", Started: time.Now(), Geo: "none", Capture: "auto"}}
	s.SetBackend("proc")
	return s
}

func TestRoutes(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	get := func(path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		return rr
	}
	if rr := get("/"); rr.Code != 200 || !strings.HasPrefix(rr.Header().Get("Content-Type"), "text/html") {
		t.Errorf("index: %d %s", rr.Code, rr.Header().Get("Content-Type"))
	}
	for _, p := range []string{"/static/style.css", "/static/app.js"} {
		if rr := get(p); rr.Code != 200 {
			t.Errorf("%s: %d", p, rr.Code)
		}
	}
	if rr := get("/nope"); rr.Code != 404 {
		t.Errorf("unknown path: %d", rr.Code)
	}
	if rr := get("/api/summary?range=7d"); rr.Code != 200 {
		t.Errorf("summary: %d", rr.Code)
	} else {
		var sum store.Summary
		if err := json.Unmarshal(rr.Body.Bytes(), &sum); err != nil || sum.Connections != 1 || sum.Range != "7d" {
			t.Errorf("summary body: %v %+v", err, sum.Range)
		}
	}
	if rr := get("/api/summary?range=bad"); rr.Code != 400 {
		t.Errorf("bad range: %d", rr.Code)
	}
	rr := get("/api/events?limit=10")
	var ev struct {
		Events []json.RawMessage `json:"events"`
		Total  int               `json:"total"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &ev); err != nil || ev.Total != 1 || len(ev.Events) != 1 {
		t.Errorf("events: %v %+v", err, ev)
	}
	rr = get("/api/status")
	var st map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &st); err != nil || st["backend"] != "proc" {
		t.Errorf("status: %v %v", err, st["backend"])
	}
	// SSE: первый кадр — status, затем обработчик завершается по отмене запроса.
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, "/api/stream", nil).WithContext(ctx)
	rr = httptest.NewRecorder()
	done := make(chan struct{})
	go func() { h.ServeHTTP(rr, req); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(rr.Body.String(), "event: status") {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(rr.Body.String(), "event: status") {
		t.Errorf("stream: %q", rr.Body.String())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream handler не завершился после отмены контекста")
	}
}

func TestAuth(t *testing.T) {
	s := newTestServer(t)
	s.Auth = "u:p"
	h := s.Handler()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != 401 {
		t.Fatalf("без пароля: %d", rr.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.SetBasicAuth("u", "p")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != 200 {
		t.Fatalf("с паролем: %d", rr.Code)
	}
}
