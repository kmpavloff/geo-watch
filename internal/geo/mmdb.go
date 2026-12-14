package geo

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/oschwald/geoip2-golang/v2"
)

// MMDB — офлайн MaxMind GeoLite2/GeoIP2 City (или Country). Без сети и лимитов;
// файл скачивается отдельно на dev.maxmind.com (бесплатный лицензионный ключ).
type MMDB struct {
	reader *geoip2.Reader
	lang   string
	city   bool // БД содержит город и координаты
}

func OpenMMDB(path, lang string) (*MMDB, error) {
	r, err := geoip2.Open(path)
	if err != nil {
		return nil, fmt.Errorf("открытие %s: %w", path, err)
	}
	m := &MMDB{reader: r, lang: lang}
	_, err = r.City(netip.MustParseAddr("8.8.8.8"))
	var methodErr geoip2.InvalidMethodError
	if err != nil && errors.As(err, &methodErr) {
		m.city = false
	} else if err != nil {
		r.Close()
		return nil, fmt.Errorf("проверка %s: %w", path, err)
	} else {
		m.city = true
	}
	return m, nil
}

func (m *MMDB) Name() string {
	if m.city {
		return "mmdb"
	}
	return "mmdb(country)"
}

func (m *MMDB) Close() error { return m.reader.Close() }

func (m *MMDB) Batch(ctx context.Context, ips []netip.Addr) ([]*Location, error) {
	out := make([]*Location, 0, len(ips))
	now := time.Now()
	for _, ip := range ips {
		ip = ip.Unmap()
		loc := &Location{IP: ip.String(), Scope: "public", Source: "mmdb", CheckedAt: now}
		if m.city {
			c, err := m.reader.City(ip)
			if err != nil {
				return out, err
			}
			if c.HasData() {
				loc.Country = m.pick(c.Country.Names)
				loc.CountryCode = c.Country.ISOCode
				if len(c.Subdivisions) > 0 {
					loc.Region = m.pick(c.Subdivisions[0].Names)
				}
				loc.City = m.pick(c.City.Names)
				loc.TZ = c.Location.TimeZone
				if c.Location.Latitude != nil {
					loc.Lat = *c.Location.Latitude
				}
				if c.Location.Longitude != nil {
					loc.Lon = *c.Location.Longitude
				}
			}
		} else {
			c, err := m.reader.Country(ip)
			if err != nil {
				return out, err
			}
			if c.Country.HasData() {
				loc.Country = m.pick(c.Country.Names)
				loc.CountryCode = c.Country.ISOCode
			}
		}
		out = append(out, loc)
	}
	return out, nil
}

func (m *MMDB) pick(n geoip2.Names) string {
	if m.lang == "en" {
		if n.English != "" {
			return n.English
		}
	}
	if n.Russian != "" {
		return n.Russian
	}
	return n.English
}
