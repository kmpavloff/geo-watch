// Package capture наблюдает за входящими соединениями Linux-машины.
//
// Два источника: события conntrack через netlink (реальное время, нужен
// CAP_NET_ADMIN) и опрос /proc/net/tcp* (запасной вариант, только TCP).
package capture

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Event — одно входящее соединение либо серия соединений с одного адреса
// за короткое окно (сканер портов превращается в одну запись с Count > 1).
type Event struct {
	ID      int64     `json:"id"`
	Time    time.Time `json:"t"`
	Proto   string    `json:"proto"`
	SrcIP   string    `json:"src"`
	SrcPort uint16    `json:"sport"`
	DstIP   string    `json:"dst"`
	DstPort uint16    `json:"dport"`
	Count   int       `json:"n"`
	Ports   []uint16  `json:"ports,omitempty"`
	State   string    `json:"state,omitempty"`
	Process string    `json:"proc,omitempty"`
	UID     int       `json:"uid,omitempty"`
	Backend string    `json:"backend,omitempty"`
}

// Capturer следит за системой и передаёт новые соединения в emit.
type Capturer interface {
	Name() string
	Run(ctx context.Context, emit func(Event)) error
}

// Options — общие фильтры для всех источников.
type Options struct {
	Protos          map[string]bool
	Ports           map[uint16]bool // пусто = все локальные порты
	Ignore          []netip.Prefix
	IncludeLoopback bool
	IncludeOutgoing bool
}

func (o *Options) allowed(proto string, src netip.Addr, dport uint16, loopback, incoming bool) bool {
	if !o.Protos[proto] {
		return false
	}
	if loopback && !o.IncludeLoopback {
		return false
	}
	if !incoming && !o.IncludeOutgoing {
		return false
	}
	if len(o.Ports) > 0 && !o.Ports[dport] {
		return false
	}
	src = src.Unmap()
	for _, p := range o.Ignore {
		if p.Contains(src) {
			return false
		}
	}
	return true
}

// ParseCSV разбивает "tcp, udp" в набор.
func ParseCSV(s string) map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		m[strings.ToLower(f)] = true
	}
	return m
}

// Sink объединяет события с одинаковым (протокол, источник, назначение) в
// окно window, чтобы поток из сотни подключений не превращался в сотню записей.
type Sink struct {
	emit   func(Event)
	window time.Duration

	mu      sync.Mutex
	pending map[sinkKey]*sinkItem
}

type sinkKey struct{ proto, src, dst string }

type sinkItem struct {
	ev    Event
	timer *time.Timer
}

func NewSink(emit func(Event), window time.Duration) *Sink {
	return &Sink{emit: emit, window: window, pending: map[sinkKey]*sinkItem{}}
}

func (s *Sink) Add(ev Event) {
	if ev.Count == 0 {
		ev.Count = 1
	}
	k := sinkKey{ev.Proto, ev.SrcIP, ev.DstIP}
	s.mu.Lock()
	if it, ok := s.pending[k]; ok {
		it.ev.Count += ev.Count
		if len(it.ev.Ports) < 16 && !containsPort(it.ev.Ports, ev.DstPort) && ev.DstPort != it.ev.DstPort {
			it.ev.Ports = append(it.ev.Ports, ev.DstPort)
		}
		if ev.Process != "" && it.ev.Process == "" {
			it.ev.Process = ev.Process
		}
		s.mu.Unlock()
		return
	}
	ev.Time = time.Now()
	it := &sinkItem{ev: ev}
	it.timer = time.AfterFunc(s.window, func() { s.flush(k) })
	s.pending[k] = it
	s.mu.Unlock()
}

func (s *Sink) flush(k sinkKey) {
	s.mu.Lock()
	it := s.pending[k]
	delete(s.pending, k)
	s.mu.Unlock()
	if it != nil {
		if it.timer != nil {
			it.timer.Stop()
		}
		s.emit(it.ev)
	}
}

// Flush немедленно отдаёт всё накопленное (используется при остановке).
func (s *Sink) Flush() {
	s.mu.Lock()
	keys := make([]sinkKey, 0, len(s.pending))
	for k := range s.pending {
		keys = append(keys, k)
	}
	s.mu.Unlock()
	for _, k := range keys {
		s.flush(k)
	}
}

func containsPort(ports []uint16, p uint16) bool {
	for _, v := range ports {
		if v == p {
			return true
		}
	}
	return false
}

// localAddrs знает, какие адреса принадлежат этой машине.
type LocalAddrs struct {
	mu   sync.RWMutex
	nets []netip.Prefix
}

func NewLocalAddrs() *LocalAddrs {
	l := &LocalAddrs{}
	l.refresh()
	return l
}

func (l *LocalAddrs) refresh() {
	var nets []netip.Prefix
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, i := range ifaces {
			addrs, err := i.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				if n, ok := a.(*net.IPNet); ok {
					if p, err := netip.ParsePrefix(n.String()); err == nil {
						nets = append(nets, p)
					}
				}
			}
		}
	}
	l.mu.Lock()
	l.nets = nets
	l.mu.Unlock()
}

func (l *LocalAddrs) IsLocal(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLoopback() || a.IsUnspecified() {
		return true
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	for _, p := range l.nets {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func (l *LocalAddrs) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.refresh()
		}
	}
}
