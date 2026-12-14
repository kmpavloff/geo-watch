// Package geo определяет местоположение по IP: онлайн ip-api.com (пакетные
// запросы, кэш) или офлайн MaxMind GeoLite2 (.mmdb). Частные и служебные
// адреса не геолокализируются — для них возвращается только scope.
package geo

import (
	"context"
	"net/netip"
	"time"
)

// Location — результат геолокации адреса.
type Location struct {
	IP          string    `json:"ip"`
	Scope       string    `json:"scope"` // public | private | loopback | reserved
	Country     string    `json:"country,omitempty"`
	CountryCode string    `json:"cc,omitempty"`
	Region      string    `json:"region,omitempty"`
	City        string    `json:"city,omitempty"`
	Lat         float64   `json:"lat"`
	Lon         float64   `json:"lon"`
	TZ          string    `json:"tz,omitempty"`
	ISP         string    `json:"isp,omitempty"`
	Org         string    `json:"org,omitempty"`
	AS          string    `json:"as,omitempty"`
	Source      string    `json:"source"` // ip-api | mmdb | local
	CheckedAt   time.Time `json:"checked"`
}

// Label возвращает ключ для группировки: код страны либо scope.
func (l *Location) Label() string {
	if l == nil {
		return "unknown"
	}
	if l.CountryCode != "" {
		return l.CountryCode
	}
	if l.Scope != "public" && l.Scope != "" {
		return l.Scope
	}
	return "unknown"
}

// HasCoords сообщает, можно ли поставить точку на карту.
func (l *Location) HasCoords() bool {
	return l != nil && (l.Lat != 0 || l.Lon != 0)
}

// Provider геолокализует пакет публичных адресов.
type Provider interface {
	Name() string
	Batch(ctx context.Context, ips []netip.Addr) ([]*Location, error)
}

var reservedV4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF
	netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmark
	netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2
	netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved + broadcast
}

var reservedV6 = []netip.Prefix{
	netip.MustParsePrefix("2001:db8::/32"), // documentation
	netip.MustParsePrefix("64:ff9b::/96"),  // NAT64
	netip.MustParsePrefix("100::/64"),      // discard-only
}

// Scope классифицирует адрес. Всё, что не "public", не отправляется провайдеру.
func Scope(ip netip.Addr) string {
	ip = ip.Unmap()
	switch {
	case ip.IsLoopback():
		return "loopback"
	case ip.IsUnspecified():
		return "reserved"
	case ip.IsPrivate(), ip.IsLinkLocalUnicast():
		return "private"
	case ip.IsMulticast():
		return "reserved"
	}
	for _, p := range reservedV4 {
		if p.Contains(ip) {
			return "reserved"
		}
	}
	for _, p := range reservedV6 {
		if p.Contains(ip) {
			return "reserved"
		}
	}
	return "public"
}

func localLocation(ip netip.Addr) *Location {
	return &Location{IP: ip.Unmap().String(), Scope: Scope(ip), Source: "local", CheckedAt: time.Now()}
}
