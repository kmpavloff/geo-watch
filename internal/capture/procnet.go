package capture

import (
	"context"
	"log"
	"strconv"
	"time"
)

// ProcCap находит новые входящие TCP-соединения, опрашивая /proc/net/tcp*.
//
// Направление определяется по слушающим портам: соединение, у которого
// локальный порт сейчас слушается, считается входящим. Короткоживущие
// соединения короче интервала опроса могут быть пропущены.
type ProcCap struct {
	Interval time.Duration
	Opts     *Options
	Procs    *ProcResolver
	Log      *log.Logger
}

func (ProcCap) Name() string { return "proc" }

func (p ProcCap) Run(ctx context.Context, emit func(Event)) error {
	seen := map[string]bool{}
	first := true
	t := time.NewTicker(p.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		cur := make(map[string]bool, len(seen))
		for _, proto := range []string{"tcp", "tcp6"} {
			socks, err := parseProcNet("/proc/net/" + proto)
			if err != nil {
				if p.Log != nil {
					p.Log.Printf("proc: %v", err)
				}
				continue
			}
			listen := map[uint16]bool{}
			for _, s := range socks {
				if s.State == tcpListen {
					listen[s.Local.Port()] = true
				}
			}
			for _, s := range socks {
				if s.State == tcpListen || s.Remote.Port() == 0 {
					continue
				}
				if !listen[s.Local.Port()] {
					continue // исходящее
				}
				key := proto[:3] + ":" + strconv.FormatUint(s.Inode, 10)
				cur[key] = true
				if seen[key] {
					continue
				}
				src, dst := s.Remote.Addr().Unmap(), s.Local.Addr().Unmap()
				loopback := src.IsLoopback() && dst.IsLoopback()
				if !p.Opts.allowed("tcp", src, s.Local.Port(), loopback, true) {
					continue
				}
				if first {
					continue // уже открытые на момент запуска сессии не считаем новыми
				}
				emit(Event{
					Proto:   "tcp",
					SrcIP:   src.String(),
					SrcPort: s.Remote.Port(),
					DstIP:   dst.String(),
					DstPort: s.Local.Port(),
					State:   s.StateName(),
					Process: p.Procs.ProcessForInode(s.Inode),
					UID:     s.UID,
					Backend: "proc",
				})
			}
		}
		seen = cur
		first = false
	}
}
