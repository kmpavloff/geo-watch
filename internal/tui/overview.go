package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var chartPalette = []lipgloss.Color{"#38bdf8", "#818cf8", "#34d399", "#f472b6", "#facc15", "#a3e635", "#fb7185", "#60a5fa", "#c084fc", "#2dd4bf"}
var chartSpecial = map[string]lipgloss.Color{"unknown": "#6b7280", "private": "#f59e0b", "loopback": "#fb923c", "reserved": "#9ca3af"}
var chartOther = lipgloss.Color("#4b5563")
var chartBlocks = []string{" ", "▁", "▂", "▃", "▄", "▅", "▆", "▇"}

func (m *model) keysOverview(key string) tea.Cmd {
	switch key {
	case "r", "R":
		m.rangeIx = (m.rangeIx + 1) % len(ranges)
		return m.refreshSummary()
	}
	return nil
}

// boxTitled рисует рамку с заголовком шириной W и высотой H строк.
func boxTitled(title, body string, W, H int) string {
	if W < 8 {
		return ""
	}
	// Строки длиннее содержимого обрезаем сами — иначе lipgloss перенесёт их по словам.
	bl := strings.Split(body, "\n")
	for i := range bl {
		bl[i] = fit(bl[i], W-4)
	}
	inner := cBox.Width(W-2).Height(maxInt(1, H-2)).Padding(0, 1).MaxHeight(maxInt(3, H)).Render(strings.Join(bl, "\n"))
	lines := strings.Split(inner, "\n")
	if len(lines) > H {
		lines = lines[:H]
	}
	bs := lipgloss.NewStyle().Foreground(cDim)
	if len(lines) >= 2 && H >= 3 {
		t := " " + fit(title, maxInt(1, W-6)) + " "
		fill := W - 3 - lipgloss.Width(t)
		if fill < 1 {
			fill = 1
		}
		lines[0] = bs.Render("╭─") + cBoxTitle.Render(t) + bs.Render(strings.Repeat("─", fill)) + bs.Render("╮")
	}
	return strings.Join(lines, "\n")
}

func (m *model) viewOverview() string {
	w, h := m.bodySize()
	s := m.sum

	var conns, lastHour, ips, countries, events int64
	if s != nil {
		conns, lastHour, ips, countries, events = s.Connections, s.LastHour, int64(s.IPs), int64(s.Countries), int64(s.Events)
	}
	cards := []struct{ v, l string }{
		{fmtInt(conns), "за " + m.rangeTitle()},
		{fmtInt(lastHour), "за час"},
		{fmtInt(ips), "адресов"},
		{fmtInt(countries), "стран"},
		{fmtInt(events), "записей"},
	}
	cardW := (w - 2) / len(cards)
	var rendered []string
	for _, c := range cards {
		v := lipgloss.NewStyle().Bold(true).Foreground(cAccent).Align(lipgloss.Center).Render(fit(c.v, cardW-4))
		l := cMutedSt.Align(lipgloss.Center).Render(fit(c.l, cardW-4))
		rendered = append(rendered, cBox.Width(cardW-4).Padding(0, 0).Align(lipgloss.Center).Render(v+"\n"+l))
	}
	cardsStr := lipgloss.JoinHorizontal(lipgloss.Top, rendered...)

	chartH := maxInt(8, (h-5)*45/100)
	chartStr := m.viewTimeline(w, chartH)
	listH := maxInt(4, h-4-chartH)
	half := w / 2
	left := boxTitled("Страны и сети · "+m.rangeTitle(), renderCountries(s, half-6, listH-2), half, listH)
	right := boxTitled("Адреса · "+m.rangeTitle(), renderTopIPs(s, w-half-6, listH-2), w-half, listH)
	return cardsStr + "\n" + chartStr + "\n" + lipgloss.JoinHorizontal(lipgloss.Top, left, right)
}

func (m *model) viewTimeline(w, H int) string {
	s := m.sum
	title := "Соединения по времени · " + m.rangeTitle() + "   r — сменить период"
	if s == nil {
		return boxTitled(title, cMutedSt.Render("  нет данных"), w, H)
	}
	chart, legend := renderTimeline(s, w-6, H-4)
	return boxTitled(title, chart+"\n"+legend, w, H)
}

// chartKey — страна и её цвет в порядке убывания.
type chartKey struct {
	name  string
	color lipgloss.Color
}

func chartKeys(s *Summary, limit int) ([]chartKey, []string) {
	var keys []chartKey
	var names []string
	pi := 0
	for _, c := range s.TopCountries {
		col, special := chartSpecial[c.Code]
		if !special {
			if pi >= limit {
				continue
			}
			col = chartPalette[pi%len(chartPalette)]
			pi++
		}
		name := c.Name
		if name == "" {
			name = c.Code
		}
		keys = append(keys, chartKey{c.Code, col})
		names = append(names, name)
	}
	return keys, names
}

// renderTimeline рисует столбчатый график с разбивкой по странам.
func renderTimeline(s *Summary, width, height int) (string, string) {
	tl := s.Timeline
	n := len(tl)
	axis := 10
	bars := width - axis - 1
	if bars < 4 || height < 3 {
		return cMutedSt.Render("  окно слишком узкое для графика"), ""
	}
	type bar struct {
		total int64
		by    map[string]int64
		t     int64
	}
	group := 1
	if n > bars {
		group = (n + bars - 1) / bars
	}
	var data []bar
	for i := 0; i < n; i += group {
		b := bar{t: tl[i].T, by: map[string]int64{}}
		for j := i; j < i+group && j < n; j++ {
			b.total += tl[j].Total
			for k, v := range tl[j].By {
				b.by[k] += v
			}
		}
		data = append(data, b)
	}
	var maxv int64
	for _, b := range data {
		if b.total > maxv {
			maxv = b.total
		}
	}
	if maxv == 0 {
		maxv = 1
	}
	keys, names := chartKeys(s, 6)
	H := height - 1

	rows := make([]string, H)
	cells := make([][]string, H)
	for _, b := range data {
		hv := float64(b.total) / float64(maxv) * float64(H)
		for y := 0; y < H; y++ {
			level := float64(H-y) - 0.5
			ch := " "
			color := chartOther
			if level <= hv {
				var acc float64
				for _, k := range keys {
					acc += float64(b.by[k.name]) / float64(maxv) * float64(H)
					color = k.color
					if acc >= level {
						break
					}
				}
				ch = "█"
				if frac := hv - float64(H-y-1); frac < 1 {
					ch = chartBlocks[maxInt(1, minInt(7, int(frac*7+0.5)))]
				}
			}
			cells[y] = append(cells[y], lipgloss.NewStyle().Foreground(color).Render(ch))
		}
	}
	for y := 0; y < H; y++ {
		label := ""
		switch {
		case y == 0:
			label = fmtInt(maxv)
		case y == H/2 && H >= 6:
			label = fmtInt(maxv / 2)
		}
		axisSt := lipgloss.NewStyle().Foreground(cMuted).Width(axis).Align(lipgloss.Right)
		rows[y] = axisSt.Render(label) + " " + strings.Join(cells[y], "")
	}

	// подписи времени: начало, середина, конец
	var xline = strings.Repeat(" ", axis+1)
	if len(data) > 0 {
		span := int64(group) * s.BucketSec
		fmtT := func(ts int64) string {
			t := time.Unix(ts, 0)
			switch {
			case span < 6*3600:
				return t.Format("15:04")
			case span < 86400:
				return t.Format("02.01 15:04")
			default:
				return t.Format("02.01")
			}
		}
		lab := fmtT(data[0].t)
		mid := ""
		if len(data) > 6 {
			mid = fmtT(data[len(data)/2].t)
		}
		end := fmtT(data[len(data)-1].t + span)
		line := []rune(strings.Repeat(" ", bars))
		put := func(pos int, s string) {
			r := []rune(s)
			if pos < 0 {
				pos = 0
			}
			for i := range r {
				if pos+i < len(line) {
					line[pos+i] = r[i]
				}
			}
		}
		put(0, lab)
		put(bars/2-len([]rune(mid))/2, mid)
		put(bars-len([]rune(end)), end)
		xline = strings.Repeat(" ", axis+1) + lipgloss.NewStyle().Foreground(cMuted).Render(string(line))
	}

	var legend strings.Builder
	for i, k := range keys {
		part := lipgloss.NewStyle().Foreground(k.color).Render("██") + " " + fit(names[i], 14)
		if lipgloss.Width(legend.String())+lipgloss.Width(part)+3 > width {
			legend.WriteString(cMutedSt.Render(fmt.Sprintf("  +%d", len(keys)-i)))
			break
		}
		if i > 0 {
			legend.WriteString("   ")
		}
		legend.WriteString(part)
	}
	if legend.Len() == 0 {
		legend.WriteString(cMutedSt.Render("нет соединений за период"))
	}
	return strings.Join(rows, "\n") + "\n" + xline, legend.String()
}

func (m *model) viewMap() string {
	w, h := m.bodySize()
	var markers []Marker
	if m.sum != nil {
		markers = m.sum.Markers
	}
	cols := minInt(w-2, worldW)
	mp := renderWorld(markers, cols)
	mapH := lipgloss.Height(mp)
	if pad := (w - cols) / 2; pad > 0 { // карта по центру
		ml := strings.Split(mp, "\n")
		for i := range ml {
			ml[i] = strings.Repeat(" ", pad) + ml[i]
		}
		mp = strings.Join(ml, "\n")
	}
	onMap, noGeo := 0, 0
	if m.sum != nil {
		onMap = len(m.sum.Markers)
		noGeo = maxInt(0, m.sum.IPs-len(m.sum.Markers))
	}
	legend := lipgloss.JoinHorizontal(lipgloss.Center, worldLegend(),
		cMutedSt.Render(fmt.Sprintf("  соединений за %s · адресов на карте: %s · без координат (частные, неопределённые): %s · r — период",
			m.rangeTitle(), fmtInt(int64(onMap)), fmtInt(int64(noGeo)))))
	listH := maxInt(4, h-mapH-1)
	half := w / 2
	left := boxTitled("Адреса · "+m.rangeTitle(), renderTopIPs(m.sum, half-6, listH-2), half, listH)
	right := boxTitled("Страны и сети · "+m.rangeTitle(), renderCountries(m.sum, w-half-6, listH-2), w-half, listH)
	return mp + "\n" + fit(legend, w) + "\n" + lipgloss.JoinHorizontal(lipgloss.Top, left, right)
}

// renderCountries — строки «код страна  count  bar» для левой панели.
func renderCountries(s *Summary, width, height int) string {
	if s == nil || len(s.TopCountries) == 0 {
		return cMutedSt.Render("  нет данных")
	}
	var maxv int64
	for _, c := range s.TopCountries {
		if c.Count > maxv {
			maxv = c.Count
		}
	}
	var b strings.Builder
	cntW := 10
	barW := maxInt(2, minInt(10, width-18-cntW))
	for i, c := range s.TopCountries {
		if i >= height {
			break
		}
		code := "··· "
		codeSt := cMutedSt
		if len(c.Code) == 2 {
			code = c.Code + " "
			codeSt = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
		}
		name := c.Name
		if name == "" {
			name = c.Code
		}
		nameW := maxInt(3, width-2-cntW-barW-len(code)-2)
		bar := lipgloss.NewStyle().Foreground(codeColor(c.Code)).Render(strings.Repeat("█", maxInt(1, int(float64(c.Count)/float64(maxv)*float64(barW)+0.5))))
		line := codeSt.Render(code) + padFit(name, nameW) +
			lipgloss.NewStyle().Width(cntW).Align(lipgloss.Right).Render(fmtInt(c.Count)) + " " + bar
		b.WriteString("  " + fit(line, width) + "\n")
	}
	return b.String()
}

// renderTopIPs — строки «ip  cc  count  место» для правой панели.
func renderTopIPs(s *Summary, width, height int) string {
	if s == nil || len(s.TopIPs) == 0 {
		return cMutedSt.Render("  нет данных")
	}
	var b strings.Builder
	ipW := minInt(22, maxInt(8, width/2))
	cntW := 9
	for i, t := range s.TopIPs {
		if i >= height {
			break
		}
		g := t.Geo
		cc := "·· "
		ccSt := cMutedSt
		var ipColor lipgloss.TerminalColor
		if g != nil {
			if g.CountryCode != "" {
				cc = g.CountryCode + " "
				ccSt = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
			}
			ipColor = scopeColor(g.Scope)
		}
		place := ""
		if g != nil {
			place = g.City
			if place == "" {
				place = g.ISP
			}
		}
		rest := maxInt(0, width-2-ipW-3-cntW-2)
		line := lipgloss.NewStyle().Foreground(ipColor).Render(padFit(t.IP, ipW)) + " " + ccSt.Render(cc) +
			lipgloss.NewStyle().Width(cntW).Align(lipgloss.Right).Foreground(ipColor).Render(fmtInt(t.InPart)) + "  " +
			cMutedSt.Render(padFit(place, rest))
		b.WriteString("  " + fit(line, width) + "\n")
	}
	return b.String()
}

func scopeColor(scope string) lipgloss.TerminalColor {
	if c, ok := chartSpecial[scope]; ok {
		return c
	}
	return nil
}

// codeColor — цвет кода страны в списках.
func codeColor(code string) lipgloss.Color {
	if c, ok := chartSpecial[code]; ok {
		return c
	}
	return cAccent
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
