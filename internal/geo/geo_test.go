package geo

import (
	"context"
	"net/netip"
	"os"
	"testing"
	"time"
)

func TestScope(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1":        "loopback",
		"::1":              "loopback",
		"::ffff:127.0.0.1": "loopback",
		"10.1.2.3":         "private",
		"172.16.0.1":       "private",
		"192.168.1.1":      "private",
		"fd00::1":          "private",
		"fe80::1":          "private",
		"169.254.1.1":      "private",
		"100.64.0.1":       "reserved",
		"192.0.2.1":        "reserved",
		"224.0.0.1":        "reserved",
		"0.0.0.0":          "reserved",
		"8.8.8.8":          "public",
		"2606:4700::1":     "public",
	}
	for ip, want := range cases {
		if got := Scope(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s: got %s, want %s", ip, got, want)
		}
	}
}

// TestIPAPIOnline обращается к ip-api.com; запускается только с -run и сетью.
func TestIPAPIOnline(t *testing.T) {
	if os.Getenv("GEO_WATCH_ONLINE") == "" {
		t.Skip("set GEO_WATCH_ONLINE=1 to run")
	}
	p := &IPAPI{Lang: "ru"}
	locs, err := p.Batch(context.Background(), []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("1.1.1.1")})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range locs {
		if l.CountryCode == "" || l.Lat == 0 && l.Lon == 0 {
			t.Errorf("неполный результат для %s: %+v", l.IP, l)
		}
		t.Logf("%s: %s / %s / %s (%.2f, %.2f) %s [%s]", l.IP, l.CountryCode, l.Country, l.City, l.Lat, l.Lon, l.ISP, l.AS)
	}
}

func TestServiceQueue(t *testing.T) {
	// Провайдер, возвращающий фиксированные ответы.
	var asked [][]netip.Addr
	p := &fakeProvider{asked: &asked}
	s := NewService(p, t.TempDir()+"/cache.json", nil)
	if loc := s.Lookup("10.0.0.5"); loc == nil || loc.Scope != "private" {
		t.Fatalf("private ip должен разрешаться локально: %+v", loc)
	}
	if s.Lookup("8.8.8.8") != nil {
		t.Fatal("public ip без кэша должен вернуть nil и встать в очередь")
	}
	s.Lookup("8.8.8.8") // повторный запрос не должен дублироваться
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Run(ctx)
	if !waitUntil(3*time.Second, func() bool { return s.Get("8.8.8.8") != nil }) {
		t.Fatal("адрес не геолокализован за 3 секунды")
	}
	if len(asked) != 1 || len(asked[0]) != 1 {
		t.Errorf("ожидался один пакет с одним адресом, got %+v", asked)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	s2 := NewService(p, s.cacheFile, nil)
	locs, err := s2.Load()
	if err != nil || len(locs) != 2 {
		t.Fatalf("кэш после перезагрузки: %d %+v", len(locs), err)
	}
	if s2.Get("8.8.8.8") == nil || s2.Get("8.8.8.8").Country != "Testland" {
		t.Errorf("кэш не восстановлен: %+v", s2.Get("8.8.8.8"))
	}
}

type fakeProvider struct{ asked *[][]netip.Addr }

func (f *fakeProvider) Name() string { return "fake" }
func (f *fakeProvider) Batch(ctx context.Context, ips []netip.Addr) ([]*Location, error) {
	*f.asked = append(*f.asked, ips)
	out := make([]*Location, 0, len(ips))
	for _, ip := range ips {
		out = append(out, &Location{IP: ip.String(), Scope: "public", Country: "Testland", CountryCode: "TT", Lat: 1, Lon: 2, Source: "fake"})
	}
	return out, nil
}

func waitUntil(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}
