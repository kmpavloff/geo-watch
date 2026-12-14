package capture

import (
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// procResolver сопоставляет слушающий порт с процессом, который его открыл:
// /proc/net/tcp (LISTEN → inode) → /proc/<pid>/fd (socket:[inode] → pid, comm).
// Для чужих процессов нужен root; иначе возвращается пустое имя.
type ProcResolver struct {
	mu       sync.RWMutex
	listener map[string]uint64 // "tcp:22" → inode
	owner    map[uint64]string // inode → "sshd"
	lastScan time.Time
	scanning bool
}

func NewProcResolver() *ProcResolver {
	return &ProcResolver{listener: map[string]uint64{}, owner: map[uint64]string{}}
}

func (r *ProcResolver) Run(ctx context.Context) {
	r.refreshListeners()
	r.scanOwners()
	lis := time.NewTicker(15 * time.Second)
	own := time.NewTicker(60 * time.Second)
	defer lis.Stop()
	defer own.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-lis.C:
			r.refreshListeners()
		case <-own.C:
			r.scanOwners()
		}
	}
}

func (r *ProcResolver) refreshListeners() {
	m := map[string]uint64{}
	for _, proto := range []string{"tcp", "tcp6", "udp", "udp6"} {
		socks, err := parseProcNet("/proc/net/" + proto)
		if err != nil {
			continue
		}
		for _, s := range socks {
			if s.State == tcpListen {
				m[proto[:3]+":"+strconv.Itoa(int(s.Local.Port()))] = s.Inode
			}
		}
	}
	r.mu.Lock()
	r.listener = m
	r.mu.Unlock()
}

// scanOwners обходит /proc/*/fd и строит inode → имя процесса.
func (r *ProcResolver) scanOwners() {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	m := make(map[uint64]string, 256)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		fds, err := os.ReadDir("/proc/" + e.Name() + "/fd")
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink("/proc/" + e.Name() + "/fd/" + fd.Name())
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			ino, err := strconv.ParseUint(strings.TrimSuffix(link[8:], "]"), 10, 64)
			if err != nil {
				continue
			}
			if _, ok := m[ino]; !ok {
				m[ino] = readComm(e.Name())
			}
		}
	}
	r.mu.Lock()
	r.owner = m
	r.lastScan = time.Now()
	r.mu.Unlock()
}

func readComm(pid string) string {
	b, err := os.ReadFile("/proc/" + pid + "/comm")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// processForListener возвращает имя процесса, слушающего порт (или "").
func (r *ProcResolver) ProcessForListener(proto string, port uint16) string {
	if r == nil {
		return ""
	}
	key := proto[:3] + ":" + strconv.Itoa(int(port))
	r.mu.RLock()
	ino, ok := r.listener[key]
	r.mu.RUnlock()
	if !ok {
		return ""
	}
	return r.ProcessForInode(ino)
}

func (r *ProcResolver) ProcessForInode(ino uint64) string {
	if r == nil {
		return ""
	}
	r.mu.RLock()
	n := r.owner[ino]
	stale := time.Since(r.lastScan) > 5*time.Second
	scanning := r.scanning
	r.mu.RUnlock()
	if n != "" || scanning || !stale {
		return n
	}
	// Неизвестный inode: синхронно обновляем карту (обход /proc занимает
	// десятки миллисекунд), не чаще раза в 5 секунд.
	r.mu.Lock()
	if r.scanning {
		r.mu.Unlock()
		return n
	}
	r.scanning = true
	r.mu.Unlock()
	r.scanOwners()
	r.mu.Lock()
	r.scanning = false
	n = r.owner[ino]
	r.mu.Unlock()
	return n
}
