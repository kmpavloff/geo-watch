package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func fakeData(n int) (*Status, *Summary, []*Event) {
	now := time.Now()
	st := &Status{Version: "1.0.0", Backend: "conntrack", Geo: "ip-api", Started: now.Add(-3 * time.Hour),
		Events: 2066, IPs: 24, PID: 42, Args: []string{"/usr/local/bin/geo-watch", "-data", "/var/lib/geo-watch"}}
	st.GeoStats.Resolved = 20
	sum := &Summary{Range: "24h", BucketSec: 600, Events: 2066, Connections: 111548, IPs: 24, Countries: 18, LastHour: 4499}
	sum.AllTime = AllTime{Connections: 111548, IPs: 24, Countries: 18, First: now.Add(-30 * time.Hour)}
	cc := []string{"CN", "US", "RU", "private", "NL", "SG", "loopback", "unknown"}
	for i, c := range cc {
		sum.TopCountries = append(sum.TopCountries, CountryStat{Code: c, Name: "страна " + c, Count: int64(1000 - i*100), IPs: i + 1})
	}
	for i := 0; i < 144; i++ {
		b := Bucket{T: now.Add(-24 * time.Hour).Add(time.Duration(i) * 10 * time.Minute).Unix(), Total: int64(50 + (i*37)%400)}
		b.By = map[string]int64{"CN": b.Total * 2 / 3, "US": b.Total / 3}
		sum.Timeline = append(sum.Timeline, b)
	}
	ips := []string{"203.0.113.10", "198.51.100.22", "192.168.1.30", "127.0.0.1", "2001:db8::1"}
	for i, ip := range ips {
		g := &Location{IP: ip, Scope: "public", CountryCode: "US", Country: "США", City: "Клинтон", ISP: "DigitalOcean", Lat: 38.76, Lon: -76.75}
		if strings.HasPrefix(ip, "192.168.") {
			g = &Location{IP: ip, Scope: "private"}
			g.Lat, g.Lon = 0, 0
		}
		if ip == "127.0.0.1" {
			g = &Location{IP: ip, Scope: "loopback"}
			g.Lat, g.Lon = 0, 0
		}
		t := TopIP{IP: ip, Last: now.Add(-time.Duration(i) * time.Minute), Count: int64(500 - i*90), Geo: g}
		t.InPart = t.Count
		sum.TopIPs = append(sum.TopIPs, t)
		if g.Lat != 0 || g.Lon != 0 {
			sum.Markers = append(sum.Markers, Marker{IP: ip, Lat: g.Lat, Lon: g.Lon, Count: t.Count, CC: "US", Name: "США", City: "Клинтон", Scope: "public", Last: t.Last})
		}
	}
	var evs []*Event
	for i := 0; i < n; i++ {
		ev := &Event{ID: int64(1000 - i), Time: now.Add(-time.Duration(i) * time.Minute), Proto: "tcp", SrcIP: ips[i%len(ips)],
			SrcPort: 40000, DstIP: "10.0.0.1", DstPort: uint16(22 + i%3), Count: 1, State: "SYN", Process: "sshd", Backend: "conntrack",
			Geo: sum.TopIPs[i%len(ips)].Geo}
		if i%5 == 0 {
			ev.Count = 42
			ev.Ports = []uint16{80, 443, 8080}
		}
		evs = append(evs, ev)
	}
	return st, sum, evs
}

func newTestModel(t *testing.T, w, h int) *model {
	t.Helper()
	m := newModel(NewClient(Options{Server: "127.0.0.1:1"}), "geo-watch", "/etc/default/geo-watch")
	m.w, m.h = w, h
	m.layout()
	st, sum, evs := fakeData(200)
	m.status, m.sum = st, sum
	m.setEvents(evs, 2066)
	return m
}

// TestFrameFits проверяет, что кадр ровно h строк и ни одна строка не шире терминала.
func TestFrameFits(t *testing.T) {
	for _, size := range [][2]int{{200, 55}, {120, 40}, {100, 30}, {80, 24}} {
		w, h := size[0], size[1]
		m := newTestModel(t, w, h)
		for tab := 0; tab < 4; tab++ {
			m.tab = tab
			view := m.View()
			lines := strings.Split(view, "\n")
			if len(lines) != h && len(lines) != h+1 { // последний \n даёт пустую строку только при рендеринге в терминал
				t.Errorf("%dx%d tab %d: строк %d, ожидалось %d", w, h, tab, len(lines), h)
			}
			for i, l := range lines {
				if lw := lipgloss.Width(l); lw > w {
					t.Errorf("%dx%d tab %d: строка %d шириной %d > %d: %q", w, h, tab, i+1, lw, w, l)
					break
				}
			}
		}
	}
}

func TestBox(t *testing.T) {
	out := boxTitled("Заголовок", "строка\nочень длинная строка, которая не должна вылезти за рамку и должна быть обрезана до ширины\n\nx", 40, 6)
	lines := strings.Split(out, "\n")
	if len(lines) != 6 {
		t.Fatalf("строк %d, ожидалось 6:\n%s", len(lines), out)
	}
	for i, l := range lines {
		if w := lipgloss.Width(l); w != 40 {
			t.Errorf("строка %d шириной %d, ожидалось 40: %q", i+1, w, l)
		}
	}
	if !strings.HasPrefix(lines[0], "╭─") || !strings.Contains(lines[0], "Заголовок") {
		t.Errorf("заголовок рамки: %q", lines[0])
	}
	p := padFit("абв", 6)
	if lipgloss.Width(p) != 6 || strings.TrimSpace(p) != "абв" {
		t.Errorf("padFit: %q", p)
	}
}

func TestEventsKeys(t *testing.T) {
	m := newTestModel(t, 160, 45)
	m.tab = 2
	press := func(keys ...string) {
		for _, k := range keys {
			r := []rune(k)
			km := tea.KeyMsg{Type: tea.KeyRunes, Runes: r}
			if len(r) == 1 {
				switch k {
				case "\x1b":
					km = tea.KeyMsg{Type: tea.KeyEsc}
				case "\r":
					km = tea.KeyMsg{Type: tea.KeyEnter}
				}
			}
			m.Update(km)
		}
	}
	if m.lv.sel != 0 {
		t.Fatalf("cursor at %d", m.lv.sel)
	}
	press("jj")
	if m.lv.sel != 2 {
		t.Fatalf("после jj курсор %d", m.lv.sel)
	}
	press("\r")
	if m.detail == nil || m.detail.ID != m.rows[2].ID {
		t.Fatalf("enter не открыл подробности: %+v", m.detail)
	}
	press("\x1b")
	if m.detail != nil {
		t.Fatal("esc не закрыл подробности")
	}
	press("/")
	if !m.searching {
		t.Fatal("/ не включил поиск")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("США"), Paste: true})
	if got := m.search.Value(); got != "США" {
		t.Fatalf("вставка не попала в поле: %q", got)
	}
	press("\r")
	if m.searching || m.fQ != "США" {
		t.Fatalf("enter не применил поиск: searching=%v fQ=%q", m.searching, m.fQ)
	}
	press("c")
	if m.fQ != "" {
		t.Fatal("c не сбросил фильтры")
	}
	press("p")
	if !m.paused {
		t.Fatal("p не включил паузу")
	}
	m.onLiveEvent(&Event{ID: 2, Time: time.Now(), Proto: "tcp", SrcIP: "1.2.3.4", DstPort: 22, Count: 1})
	if len(m.pending) != 1 {
		t.Fatalf("в паузе pending=%d", len(m.pending))
	}
	press("p") // сняли паузу: накопленное вставляется, курсор на вершине
	if len(m.pending) != 0 || m.rows[0].ID != 2 {
		t.Fatalf("после снятия паузы pending=%d rows[0]=%d", len(m.pending), m.rows[0].ID)
	}
	press("j") // ушли с вершины — новые события копятся
	m.onLiveEvent(&Event{ID: 1, Time: time.Now(), Proto: "tcp", SrcIP: "1.2.3.4", DstPort: 22, Count: 1})
	if len(m.pending) != 1 {
		t.Fatalf("вне вершины pending=%d", len(m.pending))
	}
	press("g")
	if len(m.pending) != 0 || m.rows[0].ID != 1 {
		t.Fatalf("после возврата к вершине pending=%d rows[0]=%d", len(m.pending), m.rows[0].ID)
	}
	// быстро нажатые «3r» одним сообщением: смена вкладки и периода.
	press("1")
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2r")})
	if m.tab != 1 || m.rangeIx != 2 {
		t.Fatalf("составная клавиша: tab=%d range=%d", m.tab, m.rangeIx)
	}
}

func TestEventColumns(t *testing.T) {
	for _, w := range []int{60, 80, 100, 120, 160, 220} {
		c := eventColumns(w)
		sum := 0
		for _, x := range c.widths {
			sum += x
		}
		if sum > w-1 {
			t.Errorf("w=%d: колонки %v занимают %d", w, c.widths, sum)
		}
		if len(c.headers) < 4 {
			t.Errorf("w=%d: колонок %d", w, len(c.headers))
		}
	}
}

func TestWorld(t *testing.T) {
	land := [][2]float64{{55.75, 37.62}, {41.5, -78}, {-25, 134}, {35.7, 139.7}, {48.85, 2.35}, {-35.3, 149.1}}
	water := [][2]float64{{0, -140}, {-30, -20}, {50, -30}, {20, 65}}
	for _, p := range land {
		x, y := worldXY(p[0], p[1])
		if !worldLand[y][x] {
			t.Errorf("%v попал в воду (%d,%d)", p, x, y)
		}
	}
	for _, p := range water {
		x, y := worldXY(p[0], p[1])
		if worldLand[y][x] {
			t.Errorf("%v попал на сушу (%d,%d)", p, x, y)
		}
	}
	_, sum, _ := fakeData(1)
	for _, cols := range []int{100, 80, 60, 40} {
		out := renderWorld(sum.Markers, cols)
		lines := strings.Split(out, "\n")
		if len(lines) != cols/4 {
			t.Errorf("cols=%d: строк %d", cols, len(lines))
		}
		for _, l := range lines {
			if lw := lipgloss.Width(l); lw != cols {
				t.Errorf("cols=%d: ширина строки %d", cols, lw)
			}
		}
	}
}
