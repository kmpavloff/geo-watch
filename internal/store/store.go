// Package store хранит журнал соединений: события в памяти (с ограничением
// по возрасту и количеству), агрегаты по IP за всё время, append-only
// events.jsonl и периодический снимок state.json для быстрого старта.
package store

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"geo-watch/internal/capture"
	"geo-watch/internal/geo"
)

const (
	journalName  = "events.jsonl"
	snapshotName = "state.json"
	snapshotVer  = 1
)

type Options struct {
	Dir            string
	Retention      time.Duration // сколько хранить детальные события
	MaxEvents      int           // максимум событий в памяти
	MaxIPs         int           // максимум агрегатов по адресам (0 = без лимита)
	SnapshotEvery  time.Duration
	JournalMaxSize int64 // ротация events.jsonl
}

// IPStat — сводка по одному адресу за всё время работы.
type IPStat struct {
	IP    string           `json:"ip"`
	First time.Time        `json:"first"`
	Last  time.Time        `json:"last"`
	Count int64            `json:"count"` // соединений
	Ports map[uint16]int64 `json:"ports,omitempty"`
	Geo   *geo.Location    `json:"geo,omitempty"`
}

// EventView — событие с присоединённой геолокацией (для API).
type EventView struct {
	*capture.Event
	Geo *geo.Location `json:"geo,omitempty"`
}

// Msg — сообщение подписчикам (SSE): новое событие или свежая геолокация.
type Msg struct {
	Type  string        `json:"type,omitempty"` // event | geo
	Event *EventView    `json:"event,omitempty"`
	Geo   *geo.Location `json:"geo,omitempty"`
}

type snapshot struct {
	Version      int                `json:"version"`
	NextID       int64              `json:"nextId"`
	LastEventID  int64              `json:"lastEventId"`
	Total        int64              `json:"total"`
	First        time.Time          `json:"first"`
	Last         time.Time          `json:"last"`
	SavedAt      time.Time          `json:"savedAt"`
	IPs          map[string]*IPStat `json:"ips"`
	RecentEvents []*capture.Event   `json:"recent,omitempty"`
}

type Store struct {
	opt Options
	log *log.Logger
	geo *geo.Service

	mu      sync.RWMutex
	events  []*capture.Event
	ips     map[string]*IPStat
	nextID  int64
	lastID  int64
	total   int64
	first   time.Time
	last    time.Time
	subs    map[chan Msg]struct{}
	journal *os.File
	jsize   int64
	dirty   bool
}

func Open(opt Options, geoSvc *geo.Service, logger *log.Logger) (*Store, error) {
	if logger == nil {
		logger = log.Default()
	}
	if err := os.MkdirAll(opt.Dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{opt: opt, log: logger, geo: geoSvc, ips: map[string]*IPStat{}, subs: map[chan Msg]struct{}{}}
	if err := s.load(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(opt.Dir, journalName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	s.journal = f
	if st, err := f.Stat(); err == nil {
		s.jsize = st.Size()
	}
	return s, nil
}

func (s *Store) load() error {
	snapPath := filepath.Join(s.opt.Dir, snapshotName)
	var snap snapshot
	if data, err := os.ReadFile(snapPath); err == nil {
		if err := json.Unmarshal(data, &snap); err != nil {
			s.log.Printf("store: снимок %s повреждён (%v), начинаю с журнала", snapPath, err)
			snap = snapshot{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	s.mu.Lock()
	s.ips = snap.IPs
	if s.ips == nil {
		s.ips = map[string]*IPStat{}
	}
	s.nextID, s.lastID, s.total = snap.NextID, snap.LastEventID, snap.Total
	s.first, s.last = snap.First, snap.Last
	s.mu.Unlock()

	// Журнал: события после снимка попадают в агрегаты, остальные — только в список.
	path := filepath.Join(s.opt.Dir, journalName)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.restoreRecent(snap.RecentEvents)
			return nil
		}
		return err
	}
	defer f.Close()
	n, agg := 0, 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 256*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		e := new(capture.Event)
		if err := json.Unmarshal(line, e); err != nil {
			continue
		}
		n++
		if e.ID == 0 {
			e.ID = snap.NextID + int64(n)
		}
		if e.Time.IsZero() {
			e.Time = snap.SavedAt
		}
		if e.Count <= 0 {
			e.Count = 1
		}
		if e.ID > snap.LastEventID {
			agg++
			s.applyLocked(e)
		}
		s.mu.Lock()
		s.events = append(s.events, e)
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.pruneLocked()
	s.mu.Unlock()
	if n == 0 {
		s.restoreRecent(snap.RecentEvents)
	}
	if n > 0 || agg > 0 || len(snap.IPs) > 0 {
		s.log.Printf("store: загружено %d событий из журнала (%d новых после снимка), %d адресов, всего соединений %d",
			n, agg, len(s.ips), s.total)
	}
	return nil
}

func (s *Store) restoreRecent(events []*capture.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range events {
		if e == nil {
			continue
		}
		ev := *e
		s.events = append(s.events, &ev)
		if ev.ID > s.nextID {
			s.nextID = ev.ID
		}
	}
}

// applyLocked обновляет агрегаты (вызывается под блокировкой на запись).
func (s *Store) applyLocked(e *capture.Event) {
	if e.ID > s.nextID {
		s.nextID = e.ID
	}
	if e.ID > s.lastID {
		s.lastID = e.ID
	}
	if s.first.IsZero() || e.Time.Before(s.first) {
		s.first = e.Time
	}
	if e.Time.After(s.last) {
		s.last = e.Time
	}
	s.total += int64(e.Count)
	st := s.ips[e.SrcIP]
	if st == nil {
		st = &IPStat{IP: e.SrcIP, First: e.Time, Ports: map[uint16]int64{}}
		s.ips[e.SrcIP] = st
		// При восстановлении из журнала адрес мог ещё не геолокализоваться:
		// Lookup вернёт кэш или поставит адрес в очередь.
		if s.geo != nil && st.Geo == nil {
			st.Geo = s.geo.Lookup(e.SrcIP)
		}
	}
	st.Count += int64(e.Count)
	if e.Time.After(st.Last) {
		st.Last = e.Time
	}
	if e.Time.Before(st.First) {
		st.First = e.Time
	}
	st.Ports[e.DstPort] += int64(e.Count)
}

// Add регистрирует новое событие, пишет его в журнал и рассылает подписчикам.
func (s *Store) Add(ev capture.Event) *capture.Event {
	e := ev
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if e.Count <= 0 {
		e.Count = 1
	}
	var g *geo.Location
	if s.geo != nil {
		g = s.geo.Lookup(e.SrcIP)
	}
	s.mu.Lock()
	s.nextID++
	e.ID = s.nextID
	s.lastID = e.ID
	s.applyLocked(&e)
	s.events = append(s.events, &e)
	s.pruneLocked()
	if g != nil {
		if st := s.ips[e.SrcIP]; st != nil {
			st.Geo = g
		}
	}
	s.writeJournalLocked(&e)
	s.dirty = true
	s.mu.Unlock()

	s.broadcast(Msg{Type: "event", Event: &EventView{Event: &e, Geo: g}})
	return &e
}

// SetLocation обновляет геолокацию адреса.
func (s *Store) SetLocation(loc *geo.Location) {
	s.mu.Lock()
	if st := s.ips[loc.IP]; st != nil {
		st.Geo = loc
		s.dirty = true
	}
	s.mu.Unlock()
	s.broadcast(Msg{Type: "geo", Geo: loc})
}

// SeedGeo подтягивает геолокацию из кэша для уже известных адресов.
func (s *Store) SeedGeo(locs []*geo.Location) {
	s.mu.Lock()
	n := 0
	for _, loc := range locs {
		if st := s.ips[loc.IP]; st != nil {
			st.Geo = loc
			n++
		}
	}
	s.mu.Unlock()
	if n > 0 {
		s.log.Printf("store: геолокация восстановлена для %d адресов", n)
	}
}

// GeoFor возвращает известную геолокацию адреса.
func (s *Store) GeoFor(ip string) *geo.Location {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if st := s.ips[ip]; st != nil {
		return st.Geo
	}
	return nil
}

// pruneLocked удерживает размер списка событий в заданных пределах.
func (s *Store) pruneLocked() {
	cut := time.Time{}
	if s.opt.Retention > 0 {
		cut = time.Now().Add(-s.opt.Retention)
	}
	drop := 0
	for drop < len(s.events) && s.events[drop].Time.Before(cut) {
		drop++
	}
	if max := s.opt.MaxEvents; max > 0 && len(s.events)-drop > max {
		drop += len(s.events) - drop - max + max/10
	}
	if drop > 0 {
		s.events = s.events[drop:] // без копирования; память освобождается при следующем росте
	}
}

// pruneIPsLocked ограничивает число агрегатов по адресам: на машинах,
// доступных из интернета, сканеры дают сотни тысяч уникальных IP.
func (s *Store) pruneIPsLocked() {
	max := s.opt.MaxIPs
	if max <= 0 || len(s.ips) <= max {
		return
	}
	type entry struct {
		ip   string
		last time.Time
	}
	list := make([]entry, 0, len(s.ips))
	for ip, st := range s.ips {
		list = append(list, entry{ip, st.Last})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].last.Before(list[j].last) })
	removed := len(list) - max*3/4
	for _, e := range list[:removed] {
		delete(s.ips, e.ip)
	}
	s.dirty = true
	s.log.Printf("store: удалено %d давно не встречавшихся адресов (лимит %d)", removed, max)
}

func (s *Store) writeJournalLocked(e *capture.Event) {
	if s.journal == nil {
		return
	}
	data, err := json.Marshal(e)
	if err != nil {
		return
	}
	data = append(data, '\n')
	n, err := s.journal.Write(data)
	s.jsize += int64(n)
	if err != nil {
		s.log.Printf("store: запись в журнал: %v", err)
	}
}

// Run периодически сохраняет снимок состояния.
func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(s.opt.SnapshotEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.Snapshot(); err != nil {
				s.log.Printf("store: снимок: %v", err)
			}
		}
	}
}

// Snapshot пишет state.json и при необходимости ротирует журнал.
func (s *Store) Snapshot() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	s.pruneIPsLocked()
	if !s.dirty {
		return nil
	}
	recent := s.events
	if len(recent) > 2000 {
		recent = recent[len(recent)-2000:]
	}
	snap := snapshot{
		Version: snapshotVer, NextID: s.nextID, LastEventID: s.lastID, Total: s.total,
		First: s.first, Last: s.last, SavedAt: time.Now(), IPs: s.ips, RecentEvents: recent,
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	path := filepath.Join(s.opt.Dir, snapshotName)
	if err := os.WriteFile(path+".tmp", data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	if s.journal != nil && s.opt.JournalMaxSize > 0 && s.jsize > s.opt.JournalMaxSize {
		old := filepath.Join(s.opt.Dir, "events.1.jsonl")
		_ = os.Remove(old)
		s.journal.Close()
		if err := os.Rename(filepath.Join(s.opt.Dir, journalName), old); err == nil {
			f, err := os.OpenFile(filepath.Join(s.opt.Dir, journalName), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err == nil {
				s.journal = f
				s.jsize = 0
				s.log.Printf("store: журнал ротирован → %s", filepath.Base(old))
			}
		}
	}
	s.dirty = false
	return nil
}

// Close сбрасывает накопленное и сохраняет снимок.
func (s *Store) Close() error {
	s.mu.Lock()
	s.dirty = true
	if s.journal != nil {
		s.journal.Sync()
	}
	s.mu.Unlock()
	err := s.Snapshot()
	s.mu.Lock()
	if s.journal != nil {
		s.journal.Close()
		s.journal = nil
	}
	s.mu.Unlock()
	return err
}

// Subscribe возвращает канал сообщений и функцию отписки.
func (s *Store) Subscribe() (<-chan Msg, func()) {
	ch := make(chan Msg, 256)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}
}

func (s *Store) broadcast(m Msg) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for ch := range s.subs {
		select {
		case ch <- m:
		default: // медленный клиент: событие потеряно, обновится через /api/summary
		}
	}
}

// Filter — отбор событий для /api/events.
type Filter struct {
	From, To time.Time
	IP       string
	Q        string // подстрока в IP, стране, городе, ISP, процессе
	Proto    string
	Scope    string // public | private | ...
	Limit    int
	Offset   int
}

// Events возвращает события (сначала новые) и общее число подходящих.
func (s *Store) Events(f Filter) ([]*EventView, int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*EventView, 0, f.Limit)
	total := 0
	q := lower(f.Q)
	for i := len(s.events) - 1; i >= 0; i-- {
		e := s.events[i]
		if !f.From.IsZero() && e.Time.Before(f.From) {
			break
		}
		if !f.To.IsZero() && e.Time.After(f.To) {
			continue
		}
		if f.IP != "" && e.SrcIP != f.IP {
			continue
		}
		if f.Proto != "" && e.Proto != f.Proto {
			continue
		}
		var g *geo.Location
		if st := s.ips[e.SrcIP]; st != nil {
			g = st.Geo
		}
		if f.Scope != "" && (g == nil || g.Scope != f.Scope) {
			continue
		}
		if q != "" && !matchQ(e, g, q) {
			continue
		}
		if total >= f.Offset && len(out) < f.Limit {
			out = append(out, &EventView{Event: e, Geo: g})
		}
		total++
	}
	return out, total
}

func matchQ(e *capture.Event, g *geo.Location, q string) bool {
	if strings.Contains(lower(e.SrcIP), q) || strings.Contains(lower(e.Process), q) ||
		strings.Contains(e.Proto, q) || strconv.Itoa(int(e.DstPort)) == q ||
		strconv.Itoa(int(e.SrcPort)) == q {
		return true
	}
	if g != nil {
		return strings.Contains(lower(g.Country), q) || strings.Contains(lower(g.CountryCode), q) ||
			strings.Contains(lower(g.City), q) || strings.Contains(lower(g.ISP), q) ||
			strings.Contains(lower(g.Org), q) || strings.Contains(lower(g.AS), q)
	}
	return false
}

func lower(s string) string { return strings.ToLower(s) }

// Count возвращает число событий в памяти и число адресов.
func (s *Store) Counts() (events int, ips int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.events), len(s.ips)
}

// SortedIPs возвращает агрегаты, отсортированные по числу соединений.
func (s *Store) SortedIPs() []*IPStat {
	s.mu.RLock()
	out := make([]*IPStat, 0, len(s.ips))
	for _, st := range s.ips {
		out = append(out, st)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}
