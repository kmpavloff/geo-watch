package tui

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var tabNames = []string{"Обзор", "Карта", "Журнал", "Служба"}
var ranges = []string{"1h", "24h", "7d", "30d"}

var (
	cAccent   = lipgloss.Color("#38bdf8")
	cText     = lipgloss.AdaptiveColor{Light: "#111827", Dark: "#e5e7eb"}
	cMuted    = lipgloss.AdaptiveColor{Light: "#6b7280", Dark: "#8b95a7"}
	cDim      = lipgloss.AdaptiveColor{Light: "#9ca3af", Dark: "#4b5563"}
	cOK       = lipgloss.Color("#34d399")
	cErr      = lipgloss.Color("#f87171")
	cWarn     = lipgloss.Color("#fbbf24")
	cSelBg    = lipgloss.Color("#1f2b45")
	cBox      = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cDim)
	cBoxTitle = lipgloss.NewStyle().Foreground(cAccent).Bold(true)
	cBold     = lipgloss.NewStyle().Bold(true)
	cMutedSt  = lipgloss.NewStyle().Foreground(cMuted)
)

type (
	tickMsg         time.Time
	statusMsg       struct{ st *Status }
	summaryMsg      struct{ s *Summary }
	eventsMsg       struct{ r *EventsResponse }
	streamEventMsg  struct{ ev *Event }
	streamGeoMsg    struct{ loc *Location }
	streamStatusMsg struct{ st *Status }
	streamErrMsg    struct {
		err          string
		unauthorized bool
	}
	unitMsg     struct{ info UnitInfo }
	logMsg      struct{ text string }
	execDoneMsg struct {
		what string
		err  error
	}
	fetchErrMsg struct {
		err          error
		unauthorized bool
	}
)

type model struct {
	c    *Client
	unit string
	conf string
	tab  int
	w, h int

	sp      spinner.Model
	status  *Status
	sum     *Summary
	stAt    time.Time
	sumAt   time.Time
	stBusy  bool
	sumBusy bool
	evBusy  bool

	rangeIx  int
	sumDirty bool
	dirtyAt  time.Time

	streamOK bool
	lastErr  string
	errAt    time.Time

	// журнал
	lv        listView
	rows      []*Event
	total     int
	paused    bool
	fIP       string
	fQ        string
	fProto    string
	pending   []*Event
	searching bool
	search    textinput.Model
	detail    *Event
	evAt      time.Time

	// служба
	unitInfo UnitInfo
	unitAt   time.Time
	unitBusy bool
	confirm  string
	logView  viewport.Model
	showLog  bool
	logBusy  bool

	authAsk   bool
	authInput textinput.Model
	help      bool
	ready     bool
}

func newModel(c *Client, unit, conf string) *model {
	si := textinput.New()
	si.Placeholder = "IP, страна, город, ISP, процесс…"
	si.CharLimit = 64
	si.Prompt = ""

	ai := textinput.New()
	ai.Placeholder = "логин:пароль"
	ai.CharLimit = 128
	ai.Prompt = ""
	ai.EchoMode = textinput.EchoPassword
	ai.EchoCharacter = '•'

	sp := spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(lipgloss.NewStyle().Foreground(cAccent)))

	m := &model{c: c, unit: unit, conf: conf, sp: sp, search: si, authInput: ai, w: 120, h: 40, rangeIx: 1}
	m.lv = newListView(nil, nil, cSelBg)
	m.layout()
	return m
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(m.sp.Tick, tickCmd(), m.c.StartStream(),
		fetchStatusCmd(m.c), fetchSummaryCmd(m.c, m.rangeName()), fetchEventsCmd(m.c, m.filter()), fetchUnitCmd(m.unit))
}

func tickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// rangeName — текущий период для сводки.
func (m *model) rangeName() string { return ranges[m.rangeIx] }

func (m *model) rangeTitle() string {
	switch m.rangeName() {
	case "1h":
		return "час"
	case "7d":
		return "7 дней"
	case "30d":
		return "30 дней"
	}
	return "24 часа"
}

func (m *model) filter() EventsFilter {
	return EventsFilter{IP: m.fIP, Q: m.fQ, Proto: m.fProto, Limit: 500}
}

func (m *model) fail(err error, unauthorized bool) {
	if errors.Is(err, ErrUnauthorized) {
		unauthorized = true
	}
	m.lastErr = err.Error()
	m.errAt = time.Now()
	if unauthorized {
		m.askAuth()
	}
}

func (m *model) askAuth() {
	if m.authAsk {
		return
	}
	m.authAsk = true
	m.authInput.SetValue("")
	m.authInput.Focus()
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.layout()
		return m, nil

	case tickMsg:
		var cmds []tea.Cmd
		now := time.Now()
		if (!m.streamOK || m.status == nil) && now.Sub(m.stAt) > 5*time.Second && !m.stBusy {
			m.stBusy = true
			cmds = append(cmds, fetchStatusCmd(m.c))
		}
		if m.sumDirty && now.Sub(m.dirtyAt) > 3*time.Second {
			cmds = append(cmds, m.refreshSummary())
		} else if (m.sum == nil || now.Sub(m.sumAt) > 15*time.Second) && !m.sumBusy {
			cmds = append(cmds, m.refreshSummary())
		}
		if m.tab == 3 && now.Sub(m.unitAt) > 10*time.Second && !m.unitBusy {
			m.unitBusy = true
			cmds = append(cmds, fetchUnitCmd(m.unit))
		}
		return m, tea.Batch(append(cmds, tickCmd())...)

	case statusMsg:
		m.stBusy = false
		m.stAt = time.Now()
		m.status = msg.st
		m.authAsk = false
		return m, nil

	case streamStatusMsg:
		m.status = msg.st
		m.stAt = time.Now()
		m.streamOK = true
		return m, nil

	case summaryMsg:
		m.sumBusy = false
		m.sumAt = time.Now()
		m.sum = msg.s
		m.sumDirty = false
		return m, nil

	case eventsMsg:
		m.evBusy = false
		m.evAt = time.Now()
		m.setEvents(msg.r.Events, msg.r.Total)
		m.pending = nil
		return m, nil

	case streamEventMsg:
		m.onLiveEvent(msg.ev)
		return m, nil

	case streamGeoMsg:
		m.onGeo(msg.loc)
		return m, nil

	case streamErrMsg:
		m.streamOK = false
		if msg.unauthorized {
			m.askAuth()
		}
		return m, nil

	case unitMsg:
		m.unitBusy = false
		m.unitAt = time.Now()
		m.unitInfo = msg.info
		return m, nil

	case logMsg:
		m.logBusy = false
		m.showLog = true
		m.logView.SetContent(msg.text)
		m.logView.GotoBottom()
		return m, nil

	case execDoneMsg:
		m.unitBusy = false
		m.confirm = ""
		if msg.err != nil {
			m.fail(fmt.Errorf("%s: %w", msg.what, msg.err), false)
		}
		// После перезапуска демону нужно время — обновим всё через паузу.
		time.AfterFunc(1500*time.Millisecond, func() { m.c.send(refreshMsg{}) })
		return m, fetchUnitCmd(m.unit)

	case refreshMsg:
		m.stBusy = true
		m.sumBusy = true
		m.evBusy = true
		return m, tea.Batch(fetchStatusCmd(m.c), fetchSummaryCmd(m.c, m.rangeName()), fetchEventsCmd(m.c, m.filter()))

	case fetchErrMsg:
		now := time.Now()
		m.stBusy, m.sumBusy, m.evBusy = false, false, false
		m.stAt, m.sumAt = now, now
		m.fail(msg.err, msg.unauthorized)
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.sp, cmd = m.sp.Update(msg)
		return m, cmd

	case tea.KeyMsg:
		return m.onKey(msg)
	}
	return m, nil
}

type refreshMsg struct{}

func (m *model) refreshSummary() tea.Cmd {
	m.sumBusy = true
	m.sumDirty = false
	return fetchSummaryCmd(m.c, m.rangeName())
}

func (m *model) onKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	// Вставленный (или присланный одним куском, как делает tmux) текст — в поле ввода.
	if msg.Paste {
		text := string(msg.Runes)
		switch {
		case m.authAsk:
			m.authInput.SetValue(m.authInput.Value() + text)
			m.authInput.CursorEnd()
		case m.searching:
			m.search.SetValue(m.search.Value() + text)
			m.search.CursorEnd()
		}
		return m, nil
	}
	// Быстро нажатые клавиши приходят одним сообщением («3r»): разбираем по одной.
	if msg.Type == tea.KeyRunes && len(msg.Runes) > 1 && !m.authAsk && !m.searching {
		var last tea.Cmd
		for _, r := range msg.Runes {
			_, last = m.onKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		return m, last
	}

	// Ввод логина:пароль.
	if m.authAsk {
		var cmd tea.Cmd
		switch key {
		case "enter":
			m.c.SetAuth(strings.TrimSpace(m.authInput.Value()))
			m.authAsk = false
			m.authInput.Blur()
			return m, tea.Batch(fetchStatusCmd(m.c), fetchSummaryCmd(m.c, m.rangeName()), fetchEventsCmd(m.c, m.filter()))
		case "esc":
			m.authAsk = false
			m.authInput.Blur()
			return m, nil
		}
		m.authInput, cmd = m.authInput.Update(msg)
		return m, cmd
	}

	// Поиск по журналу.
	if m.searching {
		var cmd tea.Cmd
		switch key {
		case "enter":
			m.fQ = strings.TrimSpace(m.search.Value())
			m.searching = false
			m.search.Blur()
			m.evBusy = true
			return m, fetchEventsCmd(m.c, m.filter())
		case "esc":
			m.searching = false
			m.search.Blur()
			return m, nil
		}
		m.search, cmd = m.search.Update(msg)
		return m, cmd
	}

	// Подтверждение действия.
	if m.confirm != "" {
		switch key {
		case "y", "Y", "да", "Д":
			return m, m.runConfirm()
		}
		m.confirm = ""
		return m, nil
	}

	// Общие клавиши.
	switch key {
	case "ctrl+c", "q":
		if m.showLog {
			m.showLog = false
			return m, nil
		}
		return m, tea.Quit
	case "1", "2", "3", "4":
		m.tab = int(key[0] - '1')
		m.layout()
		return m, nil
	case "tab":
		m.tab = (m.tab + 1) % len(tabNames)
		m.layout()
		return m, nil
	case "shift+tab":
		m.tab = (m.tab + len(tabNames) - 1) % len(tabNames)
		m.layout()
		return m, nil
	case "?":
		m.help = !m.help
		return m, nil
	case "esc":
		m.detail = nil
		m.help = false
		m.showLog = false
		return m, nil
	}
	if m.help {
		return m, nil
	}

	switch m.tab {
	case 0, 1:
		return m, m.keysOverview(key)
	case 2:
		return m, m.keysEvents(key)
	case 3:
		return m, m.keysDaemon(key)
	}
	return m, nil
}

// ---- команды -------------------------------------------------------------

func fetchStatusCmd(c *Client) tea.Cmd {
	return func() tea.Msg {
		st, err := c.Status()
		if err != nil {
			return fetchErrMsg{err: err, unauthorized: errors.Is(err, ErrUnauthorized)}
		}
		return statusMsg{st: st}
	}
}

func fetchSummaryCmd(c *Client, rng string) tea.Cmd {
	return func() tea.Msg {
		s, err := c.Summary(rng)
		if err != nil {
			return fetchErrMsg{err: err, unauthorized: errors.Is(err, ErrUnauthorized)}
		}
		return summaryMsg{s: s}
	}
}

func fetchEventsCmd(c *Client, f EventsFilter) tea.Cmd {
	return func() tea.Msg {
		r, err := c.Events(f)
		if err != nil {
			return fetchErrMsg{err: err, unauthorized: errors.Is(err, ErrUnauthorized)}
		}
		return eventsMsg{r: r}
	}
}

// ---- компоновка ------------------------------------------------------------

// bodySize возвращает высоту и ширину рабочей области (между шапкой и подвалом).
func (m *model) bodySize() (w, h int) {
	w = m.w
	h = m.h - lipgloss.Height(m.viewHeader()) - lipgloss.Height(m.viewFooter())
	return w, maxInt(3, h)
}

func (m *model) layout() {
	_, bh := m.bodySize()
	cols := eventColumns(m.w)
	m.lv.headers, m.lv.widths = cols.headers, cols.widths
	m.lv.height = maxInt(3, bh-3)
	m.lv.clampView()
	if m.logView.Width == 0 {
		m.logView = viewport.New(m.w-4, 10)
	}
	m.logView.Width = m.w - 4
	m.logView.Height = maxInt(3, bh-12)
	m.ready = true
}

func (m *model) View() string {
	header := m.viewHeader()
	footer := m.viewFooter()
	_, bh := m.bodySize()

	var body string
	switch {
	case m.help:
		body = m.viewHelp()
	case m.tab == 2 && m.detail != nil:
		body = m.viewDetail(m.detail)
	default:
		switch m.tab {
		case 0:
			body = m.viewOverview()
		case 1:
			body = m.viewMap()
		case 2:
			body = m.viewEvents()
		case 3:
			body = m.viewDaemon()
		}
	}
	// Подгоняем высоту: лишние строки обрезаем, недостающие дополняем;
	// слишком широкие (строка без переносов) — обрезаем по ширине терминала.
	lines := strings.Split(body, "\n")
	if len(lines) > bh {
		lines = lines[:bh]
	}
	for i := range lines {
		if lipgloss.Width(lines[i]) > m.w {
			lines[i] = fit(lines[i], m.w)
		}
	}
	for len(lines) < bh {
		lines = append(lines, "")
	}
	return header + "\n" + strings.Join(lines, "\n") + "\n" + footer
}

func (m *model) viewHeader() string {
	title := cBold.Render("geo-watch")
	var parts []string
	if m.status != nil {
		title += " " + cMutedSt.Render(m.status.Version)
		src := map[string]string{"conntrack": "conntrack", "proc": "proc"}[m.status.Backend]
		if src == "" {
			src = m.status.Backend
		}
		parts = append(parts, "источник: "+cBold.Foreground(cAccent).Render(src),
			"геолокация: "+cBold.Foreground(cAccent).Render(m.status.Geo),
			"uptime: "+cBold.Render(age(time.Since(m.status.Started))))
	}
	parts = append(parts, cMutedSt.Render(m.c.Base()))
	state := " "
	if m.streamOK {
		state = lipgloss.NewStyle().Foreground(cOK).Render("● live")
	} else if time.Since(m.errAt) < 4*time.Second {
		state = lipgloss.NewStyle().Foreground(cErr).Render("● нет связи")
	} else {
		state = lipgloss.NewStyle().Foreground(cWarn).Render(m.sp.View() + " подключение")
	}
	line1 := fit(lipgloss.JoinHorizontal(lipgloss.Bottom, title, "  "+state, "  "+strings.Join(parts, "  ")), m.w)

	var line2 string
	switch {
	case m.lastErr != "" && time.Since(m.errAt) < 6*time.Second:
		line2 = lipgloss.NewStyle().Foreground(cErr).Render("  " + fit(m.lastErr, m.w-3))
	case m.status != nil:
		g := m.status.GeoStats
		line2 = "  " + cMutedSt.Render(fit(fmt.Sprintf("адресов определено: %s   запросов геолокации: %s   ошибок: %s   записей в журнале: %s",
			fmtInt(g.Resolved), fmtInt(g.Queries), fmtInt(g.Errors), fmtInt(int64(m.status.Events))), m.w-3))
	default:
		line2 = ""
	}
	rule := lipgloss.NewStyle().Foreground(cDim).Render(strings.Repeat("─", maxInt(0, m.w)))
	return line1 + "\n" + line2 + "\n" + rule
}

func (m *model) viewFooter() string {
	var tabs []string
	for i, name := range tabNames {
		t := fmt.Sprintf(" %d %s ", i+1, name)
		if i == m.tab {
			tabs = append(tabs, lipgloss.NewStyle().Background(cAccent).Foreground(lipgloss.Color("#06121f")).Bold(true).Render(t))
		} else {
			tabs = append(tabs, lipgloss.NewStyle().Foreground(cMuted).Render(t))
		}
	}
	left := strings.Join(tabs, "│")
	var hints [][]string
	switch m.tab {
	case 0:
		hints = [][]string{{"r", "период"}, {"?", "помощь"}, {"q", "выход"}}
	case 1:
		hints = [][]string{{"r", "период"}, {"?", "помощь"}, {"q", "выход"}}
	case 2:
		hints = [][]string{{"/", "поиск"}, {"i", "фильтр по IP"}, {"p", "пауза"}, {"enter", "подробно"}, {"?", "помощь"}}
	case 3:
		hints = [][]string{{"r", "перезапуск"}, {"x", "остановить"}, {"l", "журнал"}, {"c", "настройки"}, {"?", "помощь"}}
	}
	var hs []string
	for _, h := range hints {
		hs = append(hs, lipgloss.NewStyle().Foreground(cAccent).Render(h[0])+" "+cMutedSt.Render(h[1]))
	}
	right := strings.Join(hs, "   ")
	gap := m.w - lipgloss.Width(left) - lipgloss.Width(right) - 1
	if gap < 1 {
		right = ""
		gap = 1
	}
	line := left + strings.Repeat(" ", gap) + right

	var prompt string
	switch {
	case m.authAsk:
		prompt = "  " + lipgloss.NewStyle().Foreground(cWarn).Render("Демон требует авторизации — введите логин:пароль: ") + m.authInput.View()
	case m.searching:
		prompt = "  " + cBold.Render("Поиск: ") + m.search.View() + cMutedSt.Render("  (enter — применить, esc — отмена)")
	case m.confirm != "":
		prompt = "  " + lipgloss.NewStyle().Foreground(cWarn).Render(map[string]string{
			"stop":    "Остановить службу " + m.unit + "? [y/n]",
			"enable":  "Включить автозапуск службы? [y/n]",
			"disable": "Отключить автозапуск службы? [y/n]",
		}[m.confirm])
	}
	if prompt != "" {
		return line + "\n" + fit(prompt, m.w)
	}
	return line
}

func (m *model) viewHelp() string {
	type group struct {
		title string
		keys  [][2]string
	}
	groups := []group{
		{"Общие", [][2]string{{"1…4 / tab", "вкладки"}, {"r", "период: 1 час → 24 часа → 7 дней → 30 дней"}, {"?", "эта справка"}, {"q / ctrl+c", "выход"}}},
		{"Журнал", [][2]string{{"↑/k ↓/j", "движение по записям"}, {"pgup/pgdn, g/G", "по странице, в начало/конец"}, {"p / пробел", "пауза живого потока"}, {"/", "поиск по IP, стране, городу, ISP, процессу"}, {"i", "показать только выбранный адрес"}, {"c", "сбросить фильтры"}, {"enter", "подробности соединения, IP — фильтр"}}},
		{"Служба", [][2]string{{"r", "перезапустить (sudo, спросят пароль)"}, {"x", "остановить, с подтверждением"}, {"s", "запустить"}, {"e", "включить/выключить автозапуск"}, {"l", "журнал службы (journalctl)"}, {"L", "журнал в реальном времени, ctrl+c — назад"}, {"c", "открыть настройки " + m.conf}}},
	}
	w, h := m.bodySize()
	var b strings.Builder
	b.WriteString("  " + cBoxTitle.Render("Клавиши") + "\n\n")
	for _, g := range groups {
		b.WriteString("  " + cBold.Render(g.title) + "\n")
		for _, k := range g.keys {
			b.WriteString("    " + lipgloss.NewStyle().Foreground(cAccent).Width(16).Render(k[0]) + cMutedSt.Render(k[1]) + "\n")
		}
		b.WriteString("\n")
	}
	b.WriteString(cMutedSt.Render("  Данные приходят от демона " + m.c.Base() + " в реальном времени (SSE); сводка обновляется раз в 15 секунд."))
	_ = w
	_ = h
	return b.String()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---- форматирование ----------------------------------------------------------

func fmtInt(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprintf("%d", n)
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

func age(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d с", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d мин", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d ч %d мин", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%d дн %d ч", int(d.Hours()/24), int(d.Hours())%24)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return age(time.Since(t)) + " назад"
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Local().Format("02.01 15:04:05")
}

func fmtClock(t time.Time) string { return t.Local().Format("15:04:05") }

func getenv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
