package tui

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// UnitInfo — состояние unit-файла systemd (systemctl show).
type UnitInfo struct {
	Available     bool // в системе есть systemd
	Found         bool // unit установлен
	LoadState     string
	ActiveState   string
	SubState      string
	UnitFileState string
	Description   string
	MainPID       string
	Memory        string
	Since         string
	Restarts      string
	Path          string
	Err           string
}

func queryUnit(unit string) UnitInfo {
	var info UnitInfo
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return info
	}
	info.Available = true
	out, err := exec.Command("systemctl", "show", unit+".service", "--no-pager",
		"-p", "LoadState", "-p", "ActiveState", "-p", "SubState", "-p", "UnitFileState",
		"-p", "MainPID", "-p", "MemoryCurrent", "-p", "ActiveEnterTimestamp",
		"-p", "NRestarts", "-p", "Description", "-p", "FragmentPath").Output()
	if err != nil {
		info.Err = strings.TrimSpace(err.Error())
		return info
	}
	kv := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok {
			kv[k] = v
		}
	}
	info.LoadState = kv["LoadState"]
	info.ActiveState = kv["ActiveState"]
	info.SubState = kv["SubState"]
	info.UnitFileState = kv["UnitFileState"]
	info.Description = kv["Description"]
	info.MainPID = kv["MainPID"]
	info.Since = kv["ActiveEnterTimestamp"]
	info.Restarts = kv["NRestarts"]
	info.Path = kv["FragmentPath"]
	if mem, err := strconv.ParseInt(kv["MemoryCurrent"], 10, 64); err == nil && mem > 0 {
		info.Memory = fmt.Sprintf("%.1f МБ", float64(mem)/(1<<20))
	}
	info.Found = info.LoadState != "" && info.LoadState != "not-found"
	return info
}

func fetchUnitCmd(unit string) tea.Cmd {
	return func() tea.Msg { return unitMsg{info: queryUnit(unit)} }
}

func fetchLogsCmd(unit string) tea.Cmd {
	return func() tea.Msg {
		out, err := exec.Command("journalctl", "-u", unit+".service", "-n", "500", "--no-pager", "-o", "short-iso").Output()
		if err != nil && len(out) == 0 {
			return logMsg{text: "Не удалось прочитать журнал: " + strings.TrimSpace(err.Error()) +
				"\nДля чтения системного журнала нужны права: добавьте пользователя в группу adm (sudo usermod -aG adm $USER) или запустите TUI с sudo."}
		}
		return logMsg{text: strings.TrimRight(string(out), "\n")}
	}
}

// privileged готовит команду systemctl/sudoedit: без root добавляет sudo,
// поэтому пароль запрашивается в настоящем терминале (TUI на время сворачивается).
func privileged(euid int, name string, args ...string) *exec.Cmd {
	if euid != 0 {
		return exec.Command("sudo", append([]string{name}, args...)...)
	}
	return exec.Command(name, args...)
}

func (m *model) exec(what string, cmd *exec.Cmd) tea.Cmd {
	m.unitBusy = true
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return execDoneMsg{what: what, err: err} })
}

func (m *model) runConfirm() tea.Cmd {
	what := m.confirm
	m.confirm = ""
	switch what {
	case "stop":
		return m.exec("остановка службы", privileged(os.Geteuid(), "systemctl", "stop", m.unit+".service"))
	case "enable":
		return m.exec("автозапуск", privileged(os.Geteuid(), "systemctl", "enable", m.unit+".service"))
	case "disable":
		return m.exec("выключение автозапуска", privileged(os.Geteuid(), "systemctl", "disable", m.unit+".service"))
	}
	return nil
}

func (m *model) keysDaemon(key string) tea.Cmd {
	switch key {
	case "r", "R":
		return m.exec("перезапуск службы", privileged(os.Geteuid(), "systemctl", "restart", m.unit+".service"))
	case "s", "S":
		return m.exec("запуск службы", privileged(os.Geteuid(), "systemctl", "start", m.unit+".service"))
	case "x", "X":
		m.confirm = "stop"
	case "e", "E":
		if m.unitInfo.UnitFileState == "enabled" {
			m.confirm = "disable"
		} else {
			m.confirm = "enable"
		}
	case "l":
		if m.showLog {
			m.showLog = false
		} else if !m.logBusy {
			m.logBusy = true
			return fetchLogsCmd(m.unit)
		}
	case "L":
		return m.exec("журнал службы (ctrl+c — вернуться)",
			exec.Command("journalctl", "-u", m.unit+".service", "-n", "100", "--no-pager", "-f"))
	case "c", "C":
		if os.Geteuid() != 0 {
			return m.exec("редактирование настроек", exec.Command("sudoedit", m.conf))
		}
		editor := getenv("EDITOR", getenv("VISUAL", "nano"))
		return m.exec("редактирование настроек", exec.Command(editor, m.conf))
	}
	return nil
}

// note — абзац с переносом по словам.
func (m *model) note(text string) string {
	return lipgloss.NewStyle().Width(maxInt(20, m.w-2)).Render("  "+text) + "\n"
}

// kvRow — строка «ключ значение»; при узком терминале значение переносится по словам.
func (m *model) kvRow(k, v string) string {
	w := maxInt(12, m.w-2-17)
	return "  " + cMutedSt.Width(17).Render(k) + lipgloss.NewStyle().Width(w).MaxWidth(w).Render(v)
}

func (m *model) viewDaemon() string {
	w, h := m.bodySize()
	u := m.unitInfo
	var b strings.Builder
	b.WriteString("  " + cBoxTitle.Render("Служба "+m.unit+".service") + "\n\n")

	if !u.Available {
		b.WriteString(m.note("systemd недоступен в этой системе — служба не установлена (демон может быть запущен вручную)."))
	} else if u.Err != "" {
		b.WriteString(lipgloss.NewStyle().Foreground(cErr).Render("  systemctl: "+fit(u.Err, w-16)) + "\n")
	} else if !u.Found {
		b.WriteString(m.note("unit не установлен. Установка службы: sudo ./install.sh"))
	} else {
		state := u.ActiveState
		if u.SubState != "" {
			state += " (" + u.SubState + ")"
		}
		dot := "●"
		var color lipgloss.TerminalColor = cMuted
		switch u.ActiveState {
		case "active":
			dot, color = "●", cOK
		case "failed":
			dot, color = "●", cErr
		case "activating", "reloading", "deactivating":
			dot, color = "◐", cWarn
		}
		since := u.Since
		if len(since) > 3 && strings.HasPrefix(since, systemdWeekday(since)) {
			since = strings.TrimSpace(since[3:]) // убираем день недели
		}
		line := m.kvRow("Состояние", lipgloss.NewStyle().Foreground(color).Render(dot+" "+state))
		if u.ActiveState == "active" && since != "" {
			line += cMutedSt.Render("   с " + since)
		}
		b.WriteString(line + "\n")
		autostart := u.UnitFileState
		if autostart == "" || autostart == "generated" {
			autostart = "—"
		}
		b.WriteString(m.kvRow("Автозапуск", autostart) + "\n")
		extra := ""
		if u.MainPID != "" && u.MainPID != "0" {
			extra = "   PID: " + u.MainPID
		}
		if u.Memory != "" {
			extra += "   память: " + u.Memory
		}
		if u.Restarts != "" && u.Restarts != "0" {
			extra += cMutedSt.Render("   перезапусков: " + u.Restarts)
		}
		b.WriteString(m.kvRow("Юнит", fit(u.Path, maxInt(10, w-18))) + cMutedSt.Render(extra) + "\n")
	}

	if st := m.status; st != nil {
		b.WriteString("\n  " + cMutedSt.Render("Демон (по HTTP API)") + "\n")
		b.WriteString(m.kvRow("Версия", st.Version) + cMutedSt.Render("   работает: "+age(time.Since(st.Started))) + "\n")
		b.WriteString(m.kvRow("Источник", st.Backend) + cMutedSt.Render("   геолокация: "+st.Geo) + "\n")
		args := make([]string, len(st.Args))
		copy(args, st.Args)
		b.WriteString(m.kvRow("Аргументы", strings.Join(args, " ")) + "\n")
		b.WriteString(m.kvRow("Отчёт", m.c.Base()) + cMutedSt.Render("   данные: "+st.DataDir) + "\n")
	} else if u.Found && u.ActiveState != "active" {
		b.WriteString(m.note("Демон не отвечает: служба остановлена."))
	}

	if u.Available && u.Found {
		b.WriteString("\n  " + lipgloss.NewStyle().Foreground(cAccent).Render("r") + cMutedSt.Render(" перезапустить   ") +
			lipgloss.NewStyle().Foreground(cAccent).Render("x") + cMutedSt.Render(" остановить   ") +
			lipgloss.NewStyle().Foreground(cAccent).Render("s") + cMutedSt.Render(" запустить   ") +
			lipgloss.NewStyle().Foreground(cAccent).Render("e") + cMutedSt.Render(" автозапуск вкл/выкл") + "\n")
		b.WriteString("  " + lipgloss.NewStyle().Foreground(cAccent).Render("l") + cMutedSt.Render(" журнал службы   ") +
			lipgloss.NewStyle().Foreground(cAccent).Render("L") + cMutedSt.Render(" журнал в реальном времени   ") +
			lipgloss.NewStyle().Foreground(cAccent).Render("c") + cMutedSt.Render(" настройки ("+m.conf+")   ") +
			cMutedSt.Render("действия выполняются через "+privName()))
		b.WriteString("\n")
	}

	if m.showLog {
		used := lipgloss.Height(b.String())
		m.logView.Height = maxInt(3, h-used-1)
		m.logView.Width = maxInt(10, w-4)
		title := "journalctl -u " + m.unit + " · l — скрыть"
		if m.logBusy {
			title += " · загрузка…"
		}
		b.WriteString(boxTitled(title, m.logView.View(), w, m.logView.Height+2))
	}
	return b.String()
}

func privName() string {
	if os.Geteuid() != 0 {
		return "sudo (пароль спросят в терминале)"
	}
	return "от имени root"
}

// systemdWeekday выделяет день недели из ActiveEnterTimestamp ("Wed 2026-12-10 12:00:11 MSK").
func systemdWeekday(s string) string {
	i := bytes.IndexByte([]byte(s), ' ')
	if i < 0 || i > 3 {
		return ""
	}
	return s[:i+1]
}
