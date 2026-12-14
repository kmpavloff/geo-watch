// Package report отдаёт HTML-отчёт и JSON API с живыми обновлениями через SSE.
package report

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"geo-watch/internal/geo"
	"geo-watch/internal/store"
)

//go:embed static
var static embed.FS

// Info — сведения о запуске для /api/status.
type Info struct {
	Version string
	Started time.Time
	Geo     string
	DataDir string
	Capture string   // режим из флагов
	Args    []string // аргументы запуска (пароль скрыт)
}

type Server struct {
	Store *store.Store
	Geo   *geo.Service
	Info  Info
	Auth  string // "user:pass" или пусто
	Log   *log.Logger

	backend atomic.Value // string
}

func (s *Server) SetBackend(name string) { s.backend.Store(name) }
func (s *Server) Backend() string {
	if v, ok := s.backend.Load().(string); ok {
		return v
	}
	return s.Info.Capture
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.FileServerFS(static))
	mux.HandleFunc("GET /", s.index)
	mux.HandleFunc("GET /api/summary", s.summary)
	mux.HandleFunc("GET /api/events", s.events)
	mux.HandleFunc("GET /api/stream", s.stream)
	mux.HandleFunc("GET /api/status", s.statusHandler)
	return s.withAuth(mux)
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Auth != "" {
			user, pass, ok := r.BasicAuth()
			if !ok || subtle.ConstantTimeCompare([]byte(user+":"+pass), []byte(s.Auth)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="geo-watch"`)
				http.Error(w, "Требуется авторизация", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data, err := static.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}

func (s *Server) summary(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("range")
	if name == "" {
		name = "24h"
	}
	d, ok := store.ParseRange(name)
	if !ok {
		http.Error(w, "неизвестный диапазон: "+name, http.StatusBadRequest)
		return
	}
	writeJSON(w, s.Store.Summary(name, d))
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.Filter{
		IP:     q.Get("ip"),
		Q:      q.Get("q"),
		Proto:  q.Get("proto"),
		Scope:  q.Get("scope"),
		Limit:  atoiDefault(q.Get("limit"), 100, 1, 1000),
		Offset: atoiDefault(q.Get("offset"), 0, 0, 1<<30),
	}
	f.From, f.To = parseTime(q.Get("from")), parseTime(q.Get("to"))
	list, total := s.Store.Events(f)
	writeJSON(w, map[string]any{"events": list, "total": total, "offset": f.Offset})
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n > 1e12 {
			return time.UnixMilli(n)
		}
		return time.Unix(n, 0)
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

func atoiDefault(s string, def, min, max int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	if n < min {
		return min
	}
	if n > max {
		return max
	}
	return n
}

func (s *Server) statusInfo() map[string]any {
	events, ips := s.Store.Counts()
	return map[string]any{
		"version":   s.Info.Version,
		"backend":   s.Backend(),
		"geo":       s.Info.Geo,
		"geoStats":  s.Geo.Stats(),
		"started":   s.Info.Started,
		"uptimeSec": int64(time.Since(s.Info.Started).Seconds()),
		"dataDir":   s.Info.DataDir,
		"events":    events,
		"ips":       ips,
		"pid":       os.Getpid(),
		"args":      s.Info.Args,
		"now":       time.Now(),
	}
}

func (s *Server) statusHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.statusInfo())
}

// stream — Server-Sent Events: event (новое соединение), geo (геолокация),
// status (периодический снимок состояния).
func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	h.Set("Connection", "keep-alive")

	ch, cancel := s.Store.Subscribe()
	defer cancel()
	send := func(typ string, v any) {
		data, err := json.Marshal(v)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, data)
		fl.Flush()
	}
	send("status", s.statusInfo())
	ping := time.NewTicker(15 * time.Second)
	stat := time.NewTicker(10 * time.Second)
	defer ping.Stop()
	defer stat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m := <-ch:
			send(m.Type, m)
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case <-stat.C:
			send("status", s.statusInfo())
		}
	}
}
