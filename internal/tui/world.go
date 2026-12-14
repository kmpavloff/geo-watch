package tui

import (
	"math"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var worldLand [worldH][worldW]bool

func init() {
	step := (worldW + 7) / 8 * 2 // байтов на ряд × 2 hex-символа
	for row := 0; row*step+step <= len(worldMaskHex) && row < worldH; row++ {
		line := worldMaskHex[row*step : row*step+step]
		var bits []byte
		for k := 0; k+1 < len(line); k += 2 {
			var b byte
			for _, c := range []byte{line[k], line[k+1]} {
				b <<= 4
				switch {
				case c >= '0' && c <= '9':
					b |= c - '0'
				case c >= 'a' && c <= 'f':
					b |= c - 'a' + 10
				}
			}
			bits = append(bits, b)
		}
		for x := 0; x < worldW && x/8 < len(bits); x++ {
			worldLand[row][x] = bits[x/8]&(1<<(7-uint(x%8))) != 0
		}
	}
}

// millerY — проекция Миллера: широта (градусы) → y (растёт к северу).
func millerY(lat float64) float64 {
	lat *= math.Pi / 180
	return 1.25 * math.Log(math.Tan(math.Pi/4+0.4*lat))
}

// worldXY переводит координаты в пиксели маски (ряд 0 — север).
func worldXY(lat, lon float64) (int, int) {
	lat = math.Max(-worldLatLimit, math.Min(worldLatLimit, lat))
	lon = math.Max(-179.99, math.Min(179.99, lon))
	yMax := millerY(worldLatLimit)
	x := int((lon + 180) / 360 * worldW)
	y := int((yMax - millerY(lat)) / (2 * yMax) * worldH)
	return clampInt(x, 0, worldW-1), clampInt(y, 0, worldH-1)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

var (
	waterColor = lipgloss.Color("#0d1424")
	landColor  = lipgloss.Color("#44506e")
	heatColors = [3]lipgloss.Color{"#38bdf8", "#fbbf24", "#f87171"}
	styleCache = map[[2]lipgloss.Color]lipgloss.Style{}
)

func pixelStyle(fg, bg lipgloss.Color) lipgloss.Style {
	k := [2]lipgloss.Color{fg, bg}
	if s, ok := styleCache[k]; ok {
		return s
	}
	s := lipgloss.NewStyle().Foreground(fg).Background(bg)
	styleCache[k] = s
	return s
}

// heatLevel — «нагрев» точки: 0 — суша/вода, 1..3 — число соединений.
func heatLevel(count int64) int {
	switch {
	case count >= 100:
		return 3
	case count >= 10:
		return 2
	default:
		return 1
	}
}

// renderWorld рисует карту шириной cols символов (пиксель = половина высоты
// символа, поэтому видно 2·cols/2 = cols строк пикселей).
func renderWorld(markers []Marker, cols int) string {
	if cols > worldW {
		cols = worldW
	}
	if cols < 20 {
		return ""
	}
	rows := maxInt(4, cols/4) // символьных строк; пиксельных строк вдвое больше (▀ = 2 пикселя)
	pxW, pxH := cols, rows*2

	// Нагрев в экранных пикселях: берём максимум по всем адресам в пикселе.
	heat := make([]byte, pxW*pxH)
	for _, mk := range markers {
		x, y := worldXY(mk.Lat, mk.Lon)
		sx := x * pxW / worldW
		sy := y * pxH / worldH
		if l := byte(heatLevel(mk.Count)); l > heat[sy*pxW+sx] {
			heat[sy*pxW+sx] = l
		}
	}
	// levelAt: 0 — вода, 1 — суша, 2..4 — «нагрев» (цвета heatColors).
	levelAt := func(cx, py int) int {
		if l := heat[py*pxW+cx]; l > 0 {
			return int(l) + 1
		}
		mx := cx * worldW / pxW
		my := py * worldH / pxH
		if worldLand[my][mx] {
			return 1
		}
		return 0
	}
	levelColor := func(l int) lipgloss.Color {
		if l == 1 {
			return landColor
		}
		return heatColors[l-2]
	}

	var b strings.Builder
	for r := 0; r < rows; r++ {
		for cx := 0; cx < cols; cx++ {
			top, bottom := levelAt(cx, 2*r), levelAt(cx, 2*r+1)
			switch {
			case top == 0 && bottom == 0:
				b.WriteString(pixelStyle(waterColor, waterColor).Render(" "))
			case bottom == 0:
				b.WriteString(pixelStyle(levelColor(top), waterColor).Render("▀"))
			case top == 0:
				b.WriteString(pixelStyle(levelColor(bottom), waterColor).Render("▄"))
			default:
				b.WriteString(pixelStyle(levelColor(top), levelColor(bottom)).Render("▀"))
			}
		}
		if r < rows-1 {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// worldLegend — подпись к карте в одну строку.
func worldLegend() string {
	var b strings.Builder
	for i, label := range []string{"1–9", "10–99", "100+"} {
		b.WriteString(pixelStyle(heatColors[i], heatColors[i]).Render(" "))
		b.WriteString(" " + label)
		if i < 2 {
			b.WriteString("   ")
		}
	}
	return b.String()
}
