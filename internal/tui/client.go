// Package tui — терминальный интерфейс geo-watch: статистика, карта, живой
// журнал соединений и управление службой systemd. Общается с демоном по его
// HTTP API и SSE, привилегированные действия выполняет через systemctl.
package tui

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// ErrUnauthorized — демон отвечает 401: нужен логин:пароль.
var ErrUnauthorized = errors.New("требуется авторизация (401)")

// Options — параметры запуска TUI.
type Options struct {
	Server string // адрес демона, например http://127.0.0.1:8080
	Auth   string // user:pass
	Unit   string // имя unit-файла systemd
	Config string // путь к файлу настроек службы
}

// Client — доступ к API демона.
type Client struct {
	base string
	auth string
	http *http.Client
	p    *tea.Program

	streamCtx    context.Context
	streamCancel context.CancelFunc
}

func NewClient(o Options) *Client {
	base := strings.TrimSpace(o.Server)
	if !strings.Contains(base, "://") {
		base = "http://" + base
	}
	return &Client{base: strings.TrimRight(base, "/"), auth: o.Auth, http: &http.Client{Timeout: 8 * time.Second}}
}

// SetProgram нужен потоку SSE: события отправляются в модель через p.Send.
func (c *Client) SetProgram(p *tea.Program) { c.p = p }

// SetAuth задаёт логин:пароль после ввода.
func (c *Client) SetAuth(auth string) { c.auth = auth }

// Base возвращает адрес демона.
func (c *Client) Base() string { return c.base }

func (c *Client) get(path string, q url.Values, out any) error {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if c.auth != "" {
		user, pass, _ := strings.Cut(c.auth, ":")
		req.SetBasicAuth(user, pass)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("демон недоступен: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) Status() (*Status, error) {
	var s Status
	if err := c.get("/api/status", nil, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (c *Client) Summary(rng string) (*Summary, error) {
	var s Summary
	if err := c.get("/api/summary", url.Values{"range": {rng}}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (c *Client) Events(f EventsFilter) (*EventsResponse, error) {
	if f.Limit == 0 {
		f.Limit = 500
	}
	q := url.Values{"limit": {fmt.Sprint(f.Limit)}}
	if f.IP != "" {
		q.Set("ip", f.IP)
	}
	if f.Q != "" {
		q.Set("q", f.Q)
	}
	if f.Proto != "" {
		q.Set("proto", f.Proto)
	}
	var r EventsResponse
	if err := c.get("/api/events", q, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// StartStream запускает чтение /api/stream в горутине; сообщения приходят в
// модель как streamEventMsg / streamGeoMsg / streamStatusMsg / streamErrMsg.
func (c *Client) StartStream() tea.Cmd {
	return func() tea.Msg {
		if c.streamCancel != nil {
			return nil
		}
		c.streamCtx, c.streamCancel = context.WithCancel(context.Background())
		go c.streamLoop(c.streamCtx)
		return nil
	}
}

// StopStream прекращает фоновое чтение SSE (вызывается после выхода из TUI).
func (c *Client) StopStream() {
	if c.streamCancel != nil {
		c.streamCancel()
	}
}

func (c *Client) streamLoop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := c.readStream(ctx, c.send)
		if ctx.Err() != nil {
			return
		}
		var errStr string
		if err != nil {
			errStr = err.Error()
		}
		c.send(streamErrMsg{err: errStr, unauthorized: errors.Is(err, ErrUnauthorized)})
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 10*time.Second {
			backoff *= 2
		}
	}
}

func (c *Client) send(msg tea.Msg) {
	if c.p != nil {
		c.p.Send(msg)
	}
}

// readStream читает один SSE-поток до разрыва и отдаёт сообщения в sink.
func (c *Client) readStream(ctx context.Context, sink func(tea.Msg)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/api/stream", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if c.auth != "" {
		user, pass, _ := strings.Cut(c.auth, ":")
		req.SetBasicAuth(user, pass)
	}
	client := &http.Client{} // без таймаута: соединение живёт всё время работы TUI
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("поток событий: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("поток событий: HTTP %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	var event string
	var data []string
	flush := func() {
		if len(data) == 0 {
			event, data = "", nil
			return
		}
		payload := strings.Join(data, "\n")
		var msg tea.Msg
		switch event {
		case "event":
			var m struct {
				Event *Event `json:"event"`
			}
			if json.Unmarshal([]byte(payload), &m) == nil && m.Event != nil {
				msg = streamEventMsg{ev: m.Event}
			}
		case "geo":
			var m struct {
				Geo *Location `json:"geo"`
			}
			if json.Unmarshal([]byte(payload), &m) == nil && m.Geo != nil {
				msg = streamGeoMsg{loc: m.Geo}
			}
		case "status":
			var s Status
			if json.Unmarshal([]byte(payload), &s) == nil {
				msg = streamStatusMsg{st: &s}
			}
		}
		if msg != nil {
			sink(msg)
		}
		event, data = "", nil
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, ":"):
			// комментарий-keepalive
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	flush()
	return sc.Err()
}

// ---- типы ответов API ------------------------------------------------------

// Status — /api/status.
type Status struct {
	Version   string    `json:"version"`
	Backend   string    `json:"backend"`
	Geo       string    `json:"geo"`
	GeoStats  GeoStats  `json:"geoStats"`
	Started   time.Time `json:"started"`
	UptimeSec int64     `json:"uptimeSec"`
	DataDir   string    `json:"dataDir"`
	Events    int       `json:"events"`
	IPs       int       `json:"ips"`
	PID       int       `json:"pid"`
	Args      []string  `json:"args"`
	Now       time.Time `json:"now"`
}

// GeoStats — счётчики геолокации.
type GeoStats struct {
	Resolved  int64     `json:"resolved"`
	Unknown   int       `json:"unknown"`
	Queries   int64     `json:"queries"`
	LastQuery time.Time `json:"lastQuery"`
	Errors    int64     `json:"errors"`
	LastError string    `json:"lastError"`
}

// Summary — /api/summary.
type Summary struct {
	Generated   time.Time `json:"generated"`
	Range       string    `json:"range"`
	From        time.Time `json:"from"`
	To          time.Time `json:"to"`
	BucketSec   int64     `json:"bucketSec"`
	Events      int       `json:"events"`
	Connections int64     `json:"connections"`
	IPs         int       `json:"ips"`
	Countries   int       `json:"countries"`
	LastHour    int64     `json:"lastHour"`
	Last24h     int64     `json:"last24h"`
	AllTime     AllTime   `json:"allTime"`

	TopCountries []CountryStat `json:"topCountries"`
	TopIPs       []TopIP       `json:"topIPs"`
	Timeline     []Bucket      `json:"timeline"`
	Markers      []Marker      `json:"markers"`
}

// AllTime — итоги за всё время.
type AllTime struct {
	Connections int64     `json:"connections"`
	IPs         int       `json:"ips"`
	Countries   int       `json:"countries"`
	First       time.Time `json:"first"`
	Last        time.Time `json:"last"`
}

// CountryStat — страна за период.
type CountryStat struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	Count int64  `json:"count"`
	IPs   int    `json:"ips"`
}

// TopIP — адрес за период.
type TopIP struct {
	IP     string    `json:"ip"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	Count  int64     `json:"count"`
	Geo    *Location `json:"geo"`
	InPart int64     `json:"inRange"`
}

// Bucket — столбец графика.
type Bucket struct {
	T     int64            `json:"t"`
	Total int64            `json:"total"`
	By    map[string]int64 `json:"by"`
}

// Marker — точка на карте.
type Marker struct {
	IP    string    `json:"ip"`
	Lat   float64   `json:"lat"`
	Lon   float64   `json:"lon"`
	Count int64     `json:"count"`
	CC    string    `json:"cc"`
	Name  string    `json:"name"`
	City  string    `json:"city"`
	Scope string    `json:"scope"`
	Last  time.Time `json:"last"`
}

// Location — геолокация адреса.
type Location struct {
	IP          string    `json:"ip"`
	Scope       string    `json:"scope"`
	Country     string    `json:"country"`
	CountryCode string    `json:"cc"`
	Region      string    `json:"region"`
	City        string    `json:"city"`
	Lat         float64   `json:"lat"`
	Lon         float64   `json:"lon"`
	TZ          string    `json:"tz"`
	ISP         string    `json:"isp"`
	Org         string    `json:"org"`
	AS          string    `json:"as"`
	Source      string    `json:"source"`
	CheckedAt   time.Time `json:"checked"`
}

// EventsFilter — фильтр журнала.
type EventsFilter struct {
	IP    string
	Q     string
	Proto string
	Limit int
}

// EventsResponse — /api/events.
type EventsResponse struct {
	Events []*Event `json:"events"`
	Total  int      `json:"total"`
}

// Event — одно соединение.
type Event struct {
	ID      int64     `json:"id"`
	Time    time.Time `json:"t"`
	Proto   string    `json:"proto"`
	SrcIP   string    `json:"src"`
	SrcPort uint16    `json:"sport"`
	DstIP   string    `json:"dst"`
	DstPort uint16    `json:"dport"`
	Count   int       `json:"n"`
	Ports   []uint16  `json:"ports"`
	State   string    `json:"state"`
	Process string    `json:"proc"`
	UID     int       `json:"uid"`
	Backend string    `json:"backend"`
	Geo     *Location `json:"geo"`
}

// Place — «страна, город» одной строкой.
func (l *Location) Place() string {
	if l == nil {
		return "…"
	}
	switch {
	case l.CountryCode != "":
		s := l.CountryCode + " " + l.Country
		if l.City != "" {
			s += ", " + l.City
		}
		return s
	case l.Scope == "private":
		return "частная сеть"
	case l.Scope == "loopback":
		return "loopback"
	case l.Scope == "reserved":
		return "служебный"
	case l.Scope == "public":
		return "геолокация…"
	}
	return "—"
}
