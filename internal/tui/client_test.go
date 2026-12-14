package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func newFakeServer(t *testing.T, auth string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth != "" {
			user, pass, ok := r.BasicAuth()
			if !ok || user+":"+pass != auth {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/status":
			fmt.Fprint(w, `{"version":"t","backend":"conntrack","geo":"ip-api","pid":5,"args":["x","-auth","***"]}`)
		case "/api/summary":
			fmt.Fprintf(w, `{"range":%q,"connections":3,"timeline":[{"t":1,"total":3,"by":{"RU":3}}],"markers":[{"ip":"1.1.1.1","lat":1,"lon":2,"count":3}]}`, r.URL.Query().Get("range"))
		case "/api/events":
			q := r.URL.Query()
			fmt.Fprintf(w, `{"events":[{"id":9,"src":%q,"proto":"tcp","n":1,"geo":{"ip":"1.1.1.1","scope":"public","cc":"RU","country":"Россия"}}],"total":1}`, q.Get("ip"))
		case "/api/stream":
			fl, _ := w.(http.Flusher)
			w.Header().Set("Content-Type", "text/event-stream")
			// комментарии, multi-line data и все три типа событий
			fmt.Fprint(w, ": ping\n\n")
			fmt.Fprint(w, "event: status\ndata: {\"backend\":\"proc\",\"pid\":7}\n\n")
			fmt.Fprint(w, "event: event\n")
			fmt.Fprint(w, "data: {\"event\":{\"id\":10,\"src\":\"2.2.2.2\",\"proto\":\"udp\",\"n\":4,\ndata:  \"geo\":null}}\n\n")
			fmt.Fprint(w, "event: geo\ndata: {\"geo\":{\"ip\":\"2.2.2.2\",\"cc\":\"DE\",\"lat\":5,\"lon\":6}}\n\n")
			fmt.Fprint(w, "event: event\ndata: not-json\n\n")
			if fl != nil {
				fl.Flush()
			}
			<-r.Context().Done() // держим соединение, пока клиент не отключится
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestClientStream(t *testing.T) {
	srv := newFakeServer(t, "")
	defer srv.Close()
	c := NewClient(Options{Server: srv.URL})
	var got []tea.Msg
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.readStream(ctx, func(m tea.Msg) { got = append(got, m) }) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(got) < 3 {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("readStream не завершился после отмены")
	}
	if len(got) != 3 {
		t.Fatalf("сообщений %d, ожидалось 3: %+v", len(got), got)
	}
	if m := got[0].(streamStatusMsg); m.st.Backend != "proc" || m.st.PID != 7 {
		t.Errorf("status: %+v", m.st)
	}
	if m := got[1].(streamEventMsg); m.ev.ID != 10 || m.ev.Count != 4 || m.ev.Proto != "udp" {
		t.Errorf("event (multi-line data): %+v", m.ev)
	}
	if m := got[2].(streamGeoMsg); m.loc.IP != "2.2.2.2" || m.loc.CountryCode != "DE" {
		t.Errorf("geo: %+v", m.loc)
	}
}

func TestClientAPI(t *testing.T) {
	srv := newFakeServer(t, "u:p")
	defer srv.Close()

	c := NewClient(Options{Server: srv.URL + "/", Auth: "u:p"})
	st, err := c.Status()
	if err != nil || st.Backend != "conntrack" || st.PID != 5 {
		t.Fatalf("Status: %v %+v", err, st)
	}
	sum, err := c.Summary("7d")
	if err != nil || sum.Range != "7d" || len(sum.Markers) != 1 {
		t.Fatalf("Summary: %v %+v", err, sum)
	}
	ev, err := c.Events(EventsFilter{IP: "1.1.1.1", Q: "rus", Proto: "tcp"})
	if err != nil || ev.Total != 1 || ev.Events[0].SrcIP != "1.1.1.1" || ev.Events[0].Geo.Place() != "RU Россия" {
		t.Fatalf("Events: %v %+v", err, ev)
	}

	noAuth := NewClient(Options{Server: srv.URL})
	if _, err := noAuth.Status(); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("ожидался ErrUnauthorized, got %v", err)
	}
	if _, err := noAuth.Summary("24h"); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("Summary без пароля: %v", err)
	}

	// адрес без схемы и без слеша на конце
	c2 := NewClient(Options{Server: strings.TrimPrefix(srv.URL, "http://"), Auth: "u:p"})
	if _, err := c2.Status(); err != nil {
		t.Errorf("адрес без схемы: %v", err)
	}
}
