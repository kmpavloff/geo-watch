package geo

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/netip"
	"os"
	"sync"
	"time"
)

// Service асинхронно геолокализирует адреса через провайдера, кэширует
// результаты в памяти и в файле, чтобы после перезапуска не спрашивать заново.
type Service struct {
	provider  Provider
	cacheFile string
	log       *log.Logger

	OnResolve func(*Location) // вызывается для каждого нового результата

	mu       sync.RWMutex
	cache    map[string]*Location
	inflight map[string]bool
	queue    chan netip.Addr
	dirty    bool
	stats    Stats
}

// Stats — счётчики для отчёта.
type Stats struct {
	Resolved  int64     `json:"resolved"`
	Unknown   int       `json:"unknown"`
	Queries   int64     `json:"queries"`
	LastQuery time.Time `json:"lastQuery"`
	Errors    int64     `json:"errors"`
	LastError string    `json:"lastError,omitempty"`
}

// CacheFile — формат geo-cache.json.
type cacheFile struct {
	Version   int                  `json:"version"`
	Locations map[string]*Location `json:"locations"`
}

func NewService(provider Provider, cacheFile string, logger *log.Logger) *Service {
	if logger == nil {
		logger = log.Default()
	}
	return &Service{
		provider:  provider,
		cacheFile: cacheFile,
		log:       logger,
		cache:     map[string]*Location{},
		inflight:  map[string]bool{},
		queue:     make(chan netip.Addr, 10000),
	}
}

// Load читает кэш с диска и возвращает все сохранённые результаты.
func (s *Service) Load() ([]*Location, error) {
	data, err := os.ReadFile(s.cacheFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var cf cacheFile
	if err := json.Unmarshal(data, &cf); err != nil {
		return nil, err
	}
	out := make([]*Location, 0, len(cf.Locations))
	s.mu.Lock()
	for ip, loc := range cf.Locations {
		if loc == nil {
			continue
		}
		s.cache[ip] = loc
		out = append(out, loc)
	}
	s.mu.Unlock()
	return out, nil
}

// Get возвращает известный результат или nil.
func (s *Service) Get(ip string) *Location {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cache[ip]
}

// Lookup возвращает локально известный результат (включая частные адреса),
// иначе ставит адрес в очередь и возвращает nil.
func (s *Service) Lookup(ip string) *Location {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return nil
	}
	addr = addr.Unmap()
	ip = addr.String()
	s.mu.RLock()
	loc := s.cache[ip]
	s.mu.RUnlock()
	if loc != nil {
		return loc
	}
	if scope := Scope(addr); scope != "public" {
		loc = localLocation(addr)
		s.mu.Lock()
		s.cache[ip] = loc
		s.mu.Unlock()
		return loc
	}
	if s.provider == nil {
		return nil
	}
	s.mu.Lock()
	if !s.inflight[ip] && len(s.queue) < cap(s.queue) {
		s.inflight[ip] = true
		s.queue <- addr
	}
	s.mu.Unlock()
	return nil
}

// Stats возвращает счётчики.
func (s *Service) Stats() Stats {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.stats
}

func (s *Service) store(loc *Location) {
	s.mu.Lock()
	s.cache[loc.IP] = loc
	delete(s.inflight, loc.IP)
	s.dirty = true
	if loc.CountryCode != "" {
		s.stats.Resolved++
	} else {
		s.stats.Unknown++
	}
	s.mu.Unlock()
	if s.OnResolve != nil {
		s.OnResolve(loc)
	}
}

// Run запускает обработчик очереди. Для сетевых провайдеров адреса
// собираются в пакеты; при ошибке пакет повторяется с нарастающей паузой.
func (s *Service) Run(ctx context.Context) {
	if s.provider == nil {
		return
	}
	if closer, ok := s.provider.(interface{ Close() error }); ok {
		defer closer.Close()
	}
	save := time.NewTicker(60 * time.Second)
	defer save.Stop()
	window := 1500 * time.Millisecond
	if offlineName(s.provider) {
		window = 50 * time.Millisecond
	}
	var (
		batch    []netip.Addr
		timer    *time.Timer
		timerC   <-chan time.Time
		retryC   <-chan time.Time
		lastSent time.Time
		backoff  = 10 * time.Second
	)
	arm := func() {
		if timer != nil {
			timer.Stop()
		}
		timerC = nil
		if len(batch) > 0 {
			timer = time.NewTimer(window)
			timerC = timer.C
		}
	}
	send := func() {
		var failed bool
		batch, failed = s.flush(ctx, batch, &lastSent)
		if failed {
			retryC = time.After(backoff)
			backoff = min(backoff*2, 5*time.Minute)
		} else {
			backoff = 10 * time.Second
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-save.C:
			if err := s.Save(); err != nil {
				s.log.Printf("geo: сохранение кэша: %v", err)
			}
		case ip := <-s.queue:
			batch = append(batch, ip)
			if len(batch) >= 100 {
				send()
			}
			arm()
		case <-timerC:
			send()
			arm()
		case <-retryC:
			retryC = nil
			send()
			arm()
		}
	}
}

// flush отправляет накопленный пакет; при неудаче возвращает его вместе с failed=true.
func (s *Service) flush(ctx context.Context, batch []netip.Addr, lastSent *time.Time) ([]netip.Addr, bool) {
	if len(batch) == 0 {
		return nil, false
	}
	if !offlineName(s.provider) && !lastSent.IsZero() {
		// ip-api: не более 15 пакетов в минуту.
		if d := 4100*time.Millisecond - time.Since(*lastSent); d > 0 && !sleepCtx(ctx, d) {
			return batch, true
		}
	}
	*lastSent = time.Now()
	s.mu.Lock()
	s.stats.Queries++
	s.stats.LastQuery = *lastSent
	s.mu.Unlock()
	qctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	locs, err := s.provider.Batch(qctx, batch)
	cancel()
	if err != nil {
		s.mu.Lock()
		s.stats.Errors++
		s.stats.LastError = err.Error()
		s.mu.Unlock()
		s.log.Printf("geo: %v", err)
		return batch, true
	}
	byIP := make(map[string]*Location, len(locs))
	for _, l := range locs {
		byIP[l.IP] = l
	}
	for _, ip := range batch {
		if l := byIP[ip.Unmap().String()]; l != nil {
			s.store(l)
		} else {
			s.mu.Lock()
			delete(s.inflight, ip.Unmap().String())
			s.mu.Unlock()
		}
	}
	s.mu.Lock()
	s.stats.LastError = ""
	s.mu.Unlock()
	return nil, false
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func offlineName(p Provider) bool {
	n := p.Name()
	return n == "mmdb" || n == "mmdb(country)"
}

// Save записывает кэш на диск (атомарно).
func (s *Service) Save() error {
	s.mu.RLock()
	if !s.dirty {
		s.mu.RUnlock()
		return nil
	}
	cf := cacheFile{Version: 1, Locations: s.cache}
	s.mu.RUnlock()
	data, err := json.Marshal(cf)
	if err != nil {
		return err
	}
	tmp := s.cacheFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.cacheFile); err != nil {
		return err
	}
	s.mu.Lock()
	s.dirty = false
	s.mu.Unlock()
	return nil
}
