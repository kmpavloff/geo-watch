package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// cell — текст колонки с цветом.
type cell struct {
	text  string
	color lipgloss.TerminalColor
	bold  bool
}

// listRow — строка таблицы.
type listRow struct {
	cells []cell
	key   int64 // id события
}

// listView — простая таблица с курсором и прокруткой. Ширина колонок задаётся
// заранее, строка рендерится целиком (это позволяет подсвечивать выбранные
// строки и раскрашивать отдельные ячейки).
type listView struct {
	headers []string
	widths  []int
	rows    []listRow
	sel     int
	top     int
	height  int
	selBg   lipgloss.Color
	headSty lipgloss.Style
}

func newListView(headers []string, widths []int, selBg lipgloss.Color) listView {
	return listView{headers: headers, widths: widths, selBg: selBg,
		headSty: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#8b95a7"))}
}

func (l *listView) setRows(rows []listRow) {
	l.rows = rows
	if l.sel >= len(rows) {
		l.sel = len(rows) - 1
	}
	if l.sel < 0 {
		l.sel = 0
	}
	l.clampView()
}

func (l *listView) clampView() {
	if l.height <= 0 {
		l.height = 1
	}
	if l.sel < l.top {
		l.top = l.sel
	}
	if l.sel >= l.top+l.height {
		l.top = l.sel - l.height + 1
	}
	if l.top < 0 {
		l.top = 0
	}
}

func (l *listView) up(n int) {
	l.sel -= n
	if l.sel < 0 {
		l.sel = 0
	}
	l.clampView()
}

func (l *listView) down(n int) {
	if l.sel += n; l.sel >= len(l.rows) {
		l.sel = len(l.rows) - 1
	}
	if l.sel < 0 {
		l.sel = 0
	}
	l.clampView()
}

func (l *listView) pageUp()   { l.up(l.height - 1) }
func (l *listView) pageDown() { l.down(l.height - 1) }
func (l *listView) toTop()    { l.sel, l.top = 0, 0 }
func (l *listView) toBottom() {
	l.sel = len(l.rows) - 1
	if l.sel < 0 {
		l.sel = 0
	}
	l.top = l.sel - l.height + 1
	if l.top < 0 {
		l.top = 0
	}
}

// selected возвращает выбранную строку или nil.
func (l *listView) selected() *listRow {
	if l.sel >= 0 && l.sel < len(l.rows) {
		return &l.rows[l.sel]
	}
	return nil
}

func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return lipgloss.NewStyle().MaxWidth(w).Inline(true).Render(s)
}

// padFit обрезает лишнее и дополняет пробелами до w — колонки остаются ровными.
func padFit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	return lipgloss.NewStyle().Width(w).Render(fit(s, w))
}

func (l *listView) headerView() string {
	parts := make([]string, len(l.headers))
	for i, h := range l.headers {
		parts[i] = l.headSty.Width(l.widths[i]).Render(fit(h, l.widths[i]-1))
	}
	return strings.Join(parts, "")
}

func (l *listView) view() string {
	var lines []string
	for i := l.top; i < len(l.rows) && i < l.top+l.height; i++ {
		selected := i == l.sel
		var line strings.Builder
		for c, cl := range l.rows[i].cells {
			w := l.widths[c]
			st := lipgloss.NewStyle().MaxWidth(w - 1).Inline(true)
			if cl.color != nil {
				st = st.Foreground(cl.color)
			}
			if cl.bold {
				st = st.Bold(true)
			}
			if selected {
				st = st.Background(l.selBg)
			}
			pad := lipgloss.NewStyle().Width(w)
			if selected {
				pad = pad.Background(l.selBg)
			}
			line.WriteString(pad.Render(st.Render(cl.text)))
		}
		lines = append(lines, line.String())
	}
	for len(lines) < l.height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}
