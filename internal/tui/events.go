package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type colSpec struct {
	headers []string
	widths  []int
}

// eventColumns подбирает колонки по ширине терминала (w — вся ширина; две
// колонки слева занимает отступ). Основные четыре колонки сжимаются до минимума,
// дополнительные подключаются, когда для них есть место.
func eventColumns(w int) colSpec {
	type c struct {
		h      string
		w, min int
		need   int // минимальная ширина терминала
	}
	specs := []c{
		{"Время", 15, 14, 0}, {"Откуда", 22, 15, 0}, {"Порт →", 17, 10, 0}, {"Протокол", 9, 6, 0},
		{"Страна", 18, 12, 92}, {"Город", 16, 10, 112}, {"ISP / организация", 24, 12, 140}, {"Процесс", 12, 8, 160},
	}
	avail := maxInt(45, w-3)
	chosen := specs[:4]
	sum := 0
	for _, s := range chosen {
		sum += s.w
	}
	for i := 4; i < len(specs); i++ {
		if w < specs[i].need || sum+specs[i].w > avail {
			break
		}
		chosen = append(chosen, specs[i])
		sum += specs[i].w
	}
	for sum > avail { // сжимаем по кругу до минимальных ширин
		shrunk := false
		for i := range chosen {
			if sum <= avail {
				break
			}
			if d := minInt(chosen[i].w-chosen[i].min, sum-avail); d > 0 {
				chosen[i].w -= d
				sum -= d
				shrunk = true
			}
		}
		if !shrunk {
			break
		}
	}
	if extra := avail - sum; extra > 0 { // остаток: «Откуда» (IPv6 длинные), затем последняя колонка
		add := minInt(extra, 39-chosen[1].w)
		chosen[1].w += add
		chosen[len(chosen)-1].w += extra - add
	}
	var out colSpec
	for _, s := range chosen {
		out.headers = append(out.headers, s.h)
		out.widths = append(out.widths, s.w)
	}
	return out
}

func eventCells(ev *Event) []cell {
	g := ev.Geo
	var ipColor lipgloss.TerminalColor
	if g != nil {
		ipColor = scopeColor(g.Scope)
	}
	ports := []string{strconv.Itoa(int(ev.DstPort))}
	for _, p := range ev.Ports {
		ports = append(ports, strconv.Itoa(int(p)))
	}
	portStr := strings.Join(ports, ", ")
	if len(ports) > 2 {
		portStr = ports[0] + ", " + ports[1] + fmt.Sprintf(" +%d", ev.Count-2)
	}
	proto := strings.ToUpper(ev.Proto)
	if len(proto) > 5 {
		proto = proto[:5]
	}
	if ev.Count > 1 {
		proto += fmt.Sprintf(" ×%d", ev.Count)
	}
	isp := ""
	if g != nil {
		isp = g.ISP
		if isp == "" {
			isp = g.Org
		}
	}
	proc := ev.Process
	if proc == "" && ev.UID != 0 {
		proc = "uid " + strconv.Itoa(ev.UID)
	}
	city := ""
	if g != nil {
		city = g.City
	}
	return []cell{
		{text: fmtTime(ev.Time), color: cMuted},
		{text: ev.SrcIP, color: ipColor},
		{text: portStr},
		{text: proto, color: cAccent, bold: ev.Count > 1},
		{text: countryName(ev.Geo)},
		{text: city, color: cMuted},
		{text: isp, color: cMuted},
		{text: proc, color: cMuted},
	}
}

// countryName — только страна (город показывается отдельной колонкой).
func countryName(g *Location) string {
	if g == nil {
		return "…"
	}
	if g.CountryCode != "" {
		return g.CountryCode + " " + g.Country
	}
	switch g.Scope {
	case "private":
		return "частная сеть"
	case "loopback":
		return "loopback"
	case "reserved":
		return "служебный"
	case "public":
		return "геолокация…"
	}
	return "—"
}

// rebuildRows перерисовывает строки таблицы из m.rows.
func (m *model) rebuildRows() {
	spec := eventColumns(m.w)
	rows := make([]listRow, len(m.rows))
	for i, ev := range m.rows {
		cells := eventCells(ev)
		if len(cells) > len(spec.headers) {
			cells = cells[:len(spec.headers)]
		}
		rows[i] = listRow{cells: cells, key: ev.ID}
	}
	m.lv.setRows(rows)
}

func (m *model) setEvents(events []*Event, total int) {
	m.rows = events
	m.total = total
	m.rebuildRows()
	m.lv.toTop()
}

// liveMatches — проходит ли живое событие через активные фильтры.
func (m *model) liveMatches(ev *Event) bool {
	if m.fIP != "" && ev.SrcIP != m.fIP {
		return false
	}
	if m.fProto != "" && ev.Proto != m.fProto {
		return false
	}
	if m.fQ == "" {
		return true
	}
	q := strings.ToLower(m.fQ)
	hay := strings.ToLower(ev.SrcIP + " " + ev.Process + " " + ev.Proto + " " + ev.Geo.Place() + " " + ev.Geo.ISP + " " + ev.Geo.Org + " " + fmt.Sprint(ev.DstPort))
	return strings.Contains(hay, q)
}

func (m *model) onLiveEvent(ev *Event) {
	m.sumDirty = true
	m.dirtyAt = time.Now()
	if m.status != nil {
		m.status.Events++
	}
	if !m.liveMatches(ev) {
		return
	}
	m.total++
	if m.paused || m.searching || m.lv.sel != 0 {
		m.pending = append(m.pending, ev)
		if len(m.pending) > 500 {
			m.pending = m.pending[len(m.pending)-500:]
		}
		return
	}
	m.insertEvents([]*Event{ev})
}

func (m *model) flushPending() {
	if len(m.pending) == 0 {
		return
	}
	evs := m.pending
	m.pending = nil
	m.insertEvents(evs)
}

// insertEvents добавляет события в начало (они приходят по времени: старые раньше).
func (m *model) insertEvents(evs []*Event) {
	merged := make([]*Event, 0, len(evs)+len(m.rows))
	for i := len(evs) - 1; i >= 0; i-- {
		merged = append(merged, evs[i])
	}
	merged = append(merged, m.rows...)
	if len(merged) > 2000 {
		merged = merged[:2000]
	}
	m.rows = merged
	m.rebuildRows()
	m.lv.toTop()
}

func (m *model) onGeo(loc *Location) {
	m.sumDirty = true
	m.dirtyAt = time.Now()
	changed := false
	for _, ev := range m.rows {
		if ev.SrcIP == loc.IP && (ev.Geo == nil || ev.Geo.CountryCode != loc.CountryCode) {
			ev.Geo = loc
			changed = true
		}
	}
	if changed {
		m.rebuildRows()
	}
}

func (m *model) keysEvents(key string) tea.Cmd {
	if m.detail != nil {
		switch key {
		case "enter", "esc", "q", " ":
			m.detail = nil
		}
		return nil
	}
	lv := &m.lv
	switch key {
	case "up", "k":
		lv.up(1)
	case "down", "j":
		lv.down(1)
	case "pgup", "b":
		lv.pageUp()
	case "pgdown", "f":
		lv.pageDown()
	case "g", "home":
		lv.toTop()
	case "G", "end":
		lv.toBottom()
	case "p", " ":
		m.paused = !m.paused
		if !m.paused {
			m.flushPending()
		}
	case "/":
		m.searching = true
		m.search.SetValue(m.fQ)
		m.search.Focus()
		m.search.CursorEnd()
	case "i":
		if row := lv.selected(); row != nil && lv.sel < len(m.rows) {
			if m.fIP == m.rows[lv.sel].SrcIP {
				m.fIP = ""
			} else {
				m.fIP = m.rows[lv.sel].SrcIP
			}
			m.evBusy = true
			return fetchEventsCmd(m.c, m.filter())
		}
	case "c":
		if m.fIP != "" || m.fQ != "" || m.fProto != "" {
			m.fIP, m.fQ, m.fProto = "", "", ""
			m.evBusy = true
			return fetchEventsCmd(m.c, m.filter())
		}
	case "enter":
		if lv.sel < len(m.rows) {
			m.detail = m.rows[lv.sel]
		}
	case "esc":
		m.detail = nil
		return nil
	}
	if !m.paused && lv.sel == 0 {
		m.flushPending()
	}
	return nil
}

func (m *model) viewEvents() string {
	_, h := m.bodySize()
	state := lipgloss.NewStyle().Foreground(cOK).Render("● live")
	if m.paused {
		state = lipgloss.NewStyle().Foreground(cWarn).Render("‖ пауза")
	}
	if len(m.pending) > 0 {
		state += cMutedSt.Render(fmt.Sprintf("  +%d новых", len(m.pending)))
	}
	var filters []string
	if m.fIP != "" {
		filters = append(filters, "IP: "+m.fIP)
	}
	if m.fProto != "" {
		filters = append(filters, "протокол: "+strings.ToUpper(m.fProto))
	}
	if m.fQ != "" {
		filters = append(filters, "поиск: "+m.fQ)
	}
	fstr := ""
	if len(filters) > 0 {
		fstr = "   фильтры: " + lipgloss.NewStyle().Foreground(cWarn).Render(strings.Join(filters, "  ")) + cMutedSt.Render("  (c — сбросить)")
	}
	head := "  " + state + cMutedSt.Render("  всего за 30 дней: "+fmtInt(int64(m.total))) + fstr
	if len(m.rows) == 0 {
		return fit(head, m.w) + "\n" + cMutedSt.Render("  соединений пока нет"+maybeDaemonHint(m))
	}
	m.lv.height = maxInt(1, h-2)
	return fit(head, m.w) + "\n  " + m.lv.headerView() + "\n" + indent(m.lv.view(), "  ")
}

func maybeDaemonHint(m *model) string {
	if m.status != nil && m.status.Backend == "proc" {
		return "  (режим /proc видит только установившиеся TCP-соединения)"
	}
	return ""
}

func indent(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}

func (m *model) viewDetail(ev *Event) string {
	g := ev.Geo
	row := m.kvRow
	var b strings.Builder
	b.WriteString("  " + cBoxTitle.Render(fmt.Sprintf("Соединение #%d", ev.ID)) + "\n\n")
	ports := strconv.Itoa(int(ev.DstPort))
	if len(ev.Ports) > 0 {
		rest := make([]string, len(ev.Ports))
		for i, p := range ev.Ports {
			rest[i] = strconv.Itoa(int(p))
		}
		ports += "  (ещё: " + strings.Join(rest, ", ") + ")"
	}
	proc := ev.Process
	if proc == "" && ev.UID != 0 {
		proc = "uid " + strconv.Itoa(ev.UID)
	}
	b.WriteString(row("Время", fmtTime(ev.Time)+"  ("+ago(ev.Time)+")") + "\n")
	b.WriteString(row("Откуда", fmt.Sprintf("%s :%d", ev.SrcIP, ev.SrcPort)) + "\n")
	b.WriteString(row("Куда", fmt.Sprintf("%s :%s", ev.DstIP, ports)) + "\n")
	b.WriteString(row("Соединений", strconv.Itoa(ev.Count)) + "\n")
	b.WriteString(row("Протокол", strings.ToUpper(ev.Proto)+"   состояние: "+ev.State+"   источник: "+ev.Backend) + "\n")
	b.WriteString(row("Процесс", proc) + "\n")
	b.WriteString("\n")
	if g == nil {
		b.WriteString(row("Геолокация", "определяется…") + "\n")
	} else {
		b.WriteString(row("Страна", g.Place()) + "\n")
		if g.Region != "" {
			b.WriteString(row("Регион", g.Region) + "\n")
		}
		if g.Lat != 0 || g.Lon != 0 {
			b.WriteString(row("Координаты", fmt.Sprintf("%.2f, %.2f", g.Lat, g.Lon)) + "\n")
		}
		if g.TZ != "" {
			b.WriteString(row("Часовой пояс", g.TZ) + "\n")
		}
		if g.ISP != "" {
			b.WriteString(row("ISP", g.ISP) + "\n")
		}
		if g.Org != "" && g.Org != g.ISP {
			b.WriteString(row("Организация", g.Org) + "\n")
		}
		if g.AS != "" {
			b.WriteString(row("AS", g.AS) + "\n")
		}
		if g.Scope == "public" {
			b.WriteString(row("Источник данных", g.Source+" · "+fmtTime(g.CheckedAt)) + "\n")
		}
	}
	b.WriteString("\n" + cMutedSt.Render("  i — показать только этот адрес   enter/esc — назад к журналу"))
	return b.String()
}
