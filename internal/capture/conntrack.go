package capture

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/florianl/go-conntrack"
)

// Биты статуса conntrack (nf_conntrack_common.h).
const (
	ipsSeenReply uint32 = 1 << 1
	ipsAssured   uint32 = 1 << 2
)

// ConntrackCap слушает события NFNLGRP_CONNTRACK_NEW: ядро присылает сообщение
// при появлении каждой записи в таблице conntrack — включая SYN на закрытые
// порты и UDP/ICMP-потоки. Нужен CAP_NET_ADMIN (обычно запуск от root).
type ConntrackCap struct {
	Opts  *Options
	Local *LocalAddrs
	Any   func() // вызывается для любого события (используется самопроверкой)

	mu     sync.Mutex
	recent map[uint32]time.Time // ID недавно виденных потоков
}

func (c *ConntrackCap) Name() string { return "conntrack" }

func (c *ConntrackCap) Run(ctx context.Context, emit func(Event)) error {
	nfct, err := conntrack.Open(&conntrack.Config{DisableNSLockThread: true})
	if err != nil {
		return fmt.Errorf("netlink NETLINK_NETFILTER: %w", err)
	}
	_ = nfct.Con.SetReadBuffer(4 << 20)

	errCh := nfct.AttachErrChan()
	fatal := make(chan error, 1)
	go func() {
		select {
		case err, ok := <-errCh:
			if ok && err != nil {
				fatal <- err
			}
		case <-ctx.Done():
		}
	}()

	hook := func(con conntrack.Con) int {
		if c.Any != nil {
			c.Any()
		}
		if ev, ok := c.convert(con); ok {
			emit(ev)
		}
		return 0
	}
	if err := nfct.Register(ctx, conntrack.Conntrack, conntrack.NetlinkCtNew, hook); err != nil {
		// Не nfct.Close(): он ждёт горутину приёма, которая так и не была
		// запущена, и зависает навсегда.
		_ = nfct.Con.Close()
		return fmt.Errorf("подписка на события conntrack: %w", err)
	}
	defer nfct.Close()

	select {
	case <-ctx.Done():
		return nil
	case err := <-fatal:
		return fmt.Errorf("приём событий conntrack: %w", err)
	}
}

func (c *ConntrackCap) convert(con conntrack.Con) (Event, bool) {
	o := con.Origin
	if o == nil || o.Src == nil || o.Dst == nil || o.Proto == nil || o.Proto.Number == nil {
		return Event{}, false
	}
	src, ok1 := addrFromIP(*o.Src)
	dst, ok2 := addrFromIP(*o.Dst)
	if !ok1 || !ok2 {
		return Event{}, false
	}
	var status uint32
	if con.Status != nil {
		status = *con.Status
	}
	// Повторное объявление уже существующего потока (например, ожидание
	// helper'а для установленного control-соединения) — не новое соединение.
	if status&ipsSeenReply != 0 {
		return Event{}, false
	}
	if con.ID != nil && c.seenRecently(*con.ID) {
		return Event{}, false
	}

	proto := protoName(*o.Proto.Number)
	srcLocal, dstLocal := c.Local.IsLocal(src), c.Local.IsLocal(dst)
	loopback := srcLocal && dstLocal
	incoming := dstLocal // loopback-потоки считаются входящими (фильтруются отдельным флагом)

	ev := Event{Proto: proto, SrcIP: src.String(), DstIP: dst.String(), Backend: "conntrack"}
	if o.Proto.SrcPort != nil {
		ev.SrcPort = *o.Proto.SrcPort
	}
	if o.Proto.DstPort != nil {
		ev.DstPort = *o.Proto.DstPort
	}
	if !c.Opts.allowed(proto, src, ev.DstPort, loopback, incoming) {
		return Event{}, false
	}
	ev.State = describe(proto, o.Proto, status)
	if con.ProtoInfo != nil && con.ProtoInfo.TCP != nil && con.ProtoInfo.TCP.State != nil {
		if n, ok := ctTCPState(*con.ProtoInfo.TCP.State); ok {
			ev.State = n
		}
	}
	return ev, true
}

func (c *ConntrackCap) seenRecently(id uint32) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.recent) == 0 {
		c.recent = map[uint32]time.Time{}
	}
	if t, ok := c.recent[id]; ok && now.Sub(t) < 10*time.Minute {
		return true
	}
	if len(c.recent) > 100000 {
		for k, t := range c.recent {
			if now.Sub(t) >= 10*time.Minute {
				delete(c.recent, k)
			}
		}
	}
	c.recent[id] = now
	return false
}

func addrFromIP(ip net.IP) (netip.Addr, bool) {
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

func protoName(n uint8) string {
	switch n {
	case 1:
		return "icmp"
	case 6:
		return "tcp"
	case 17:
		return "udp"
	case 33:
		return "dccp"
	case 58:
		return "icmp6"
	case 132:
		return "sctp"
	}
	return fmt.Sprintf("proto-%d", n)
}

func describe(proto string, p *conntrack.ProtoTuple, status uint32) string {
	switch proto {
	case "tcp":
		if status&ipsAssured != 0 {
			return "ESTABLISHED"
		}
		return "SYN"
	case "icmp", "icmp6":
		t, c := uint8(0), uint8(0)
		if proto == "icmp" {
			if p.IcmpType != nil {
				t = *p.IcmpType
			}
			if p.IcmpCode != nil {
				c = *p.IcmpCode
			}
		} else {
			if p.Icmpv6Type != nil {
				t = *p.Icmpv6Type
			}
			if p.Icmpv6Code != nil {
				c = *p.Icmpv6Code
			}
		}
		return fmt.Sprintf("type %d/%d", t, c)
	}
	return "NEW"
}

// ctTCPState — значения enum tcp_conntrack из nf_conntrack_tcp.h. Состояния
// conntrack не привязаны к направлению: SYN клиента даёт SYN_SENT, поэтому
// названия приведены к пользовательскому виду.
func ctTCPState(s uint8) (string, bool) {
	names := []string{"NEW", "SYN", "SYN-ACK", "ESTABLISHED", "FIN_WAIT", "CLOSE_WAIT", "LAST_ACK", "TIME_WAIT", "CLOSE", "LISTEN"}
	if int(s) < len(names) {
		return names[s], true
	}
	return "", false
}
