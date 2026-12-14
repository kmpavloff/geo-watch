package store

import (
	"sort"
	"time"
)

// ParseRange понимает 1h, 24h, 7d, 30d.
func ParseRange(s string) (time.Duration, bool) {
	switch s {
	case "1h":
		return time.Hour, true
	case "24h", "":
		return 24 * time.Hour, true
	case "7d":
		return 7 * 24 * time.Hour, true
	case "30d":
		return 30 * 24 * time.Hour, true
	}
	return 0, false
}

// CountryStat — сводка по стране (или по scope для частных адресов).
type CountryStat struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	Count int64  `json:"count"`
	IPs   int    `json:"ips"`
}

// Marker — точка на карте.
type Marker struct {
	IP    string    `json:"ip"`
	Lat   float64   `json:"lat"`
	Lon   float64   `json:"lon"`
	Count int64     `json:"count"`
	CC    string    `json:"cc,omitempty"`
	Name  string    `json:"name,omitempty"`
	City  string    `json:"city,omitempty"`
	Scope string    `json:"scope,omitempty"`
	Last  time.Time `json:"last"`
}

// TopIP — адрес с числом соединений за выбранный период.
type TopIP struct {
	*IPStat
	InRange int64 `json:"inRange"`
}

// Bucket — столбец timeline.
type Bucket struct {
	T     int64            `json:"t"`
	Total int64            `json:"total"`
	By    map[string]int64 `json:"by,omitempty"`
}

type AllTime struct {
	Connections int64     `json:"connections"`
	IPs         int       `json:"ips"`
	Countries   int       `json:"countries"`
	First       time.Time `json:"first"`
	Last        time.Time `json:"last"`
}

// Summary — всё, что нужно главной странице за период.
type Summary struct {
	Generated   time.Time `json:"generated"`
	Range       string    `json:"range"`
	From        time.Time `json:"from"`
	To          time.Time `json:"to"`
	BucketSec   int64     `json:"bucketSec"`
	Events      int       `json:"events"`
	Connections int64     `json:"connections"`
	IPs         int       `json:"ips"`
	Countries   int       `json:"countries"`
	LastHour    int64     `json:"lastHour"`
	Last24h     int64     `json:"last24h"`
	AllTime     AllTime   `json:"allTime"`

	TopCountries []CountryStat `json:"topCountries"`
	TopIPs       []TopIP       `json:"topIPs"`
	Timeline     []Bucket      `json:"timeline"`
	Markers      []Marker      `json:"markers"`
}

// Summary агрегирует события за период.
func (s *Store) Summary(name string, d time.Duration) Summary {
	now := time.Now()
	from := now.Add(-d)
	bucketSec := int64(600)
	switch {
	case d <= 6*time.Hour:
		bucketSec = 300
	case d <= 36*time.Hour:
		bucketSec = 600
	case d <= 8*24*time.Hour:
		bucketSec = 3600
	default:
		bucketSec = 6 * 3600
	}
	start := from.Unix() / bucketSec * bucketSec
	nb := int((now.Unix()-start)/bucketSec) + 1
	if nb > 2000 {
		nb = 2000
	}
	buckets := make([]int64, nb)
	byCountry := make([]map[string]int64, nb)
	perIP := map[string]int64{}
	perCC := map[string]int64{}
	ipCC := map[string]string{}
	var conns, lastHour, last24h, nEvents int64

	s.mu.RLock()
	for i := len(s.events) - 1; i >= 0; i-- {
		e := s.events[i]
		if e.Time.Before(from) {
			break
		}
		n := int64(e.Count)
		nEvents++
		label := "unknown"
		if st := s.ips[e.SrcIP]; st != nil && st.Geo != nil {
			label = st.Geo.Label()
		}
		if e.Time.After(now.Add(-time.Hour)) {
			lastHour += n
		}
		last24h += n
		conns += n
		perIP[e.SrcIP] += n
		perCC[label] += n
		ipCC[e.SrcIP] = label
		bi := int((e.Time.Unix() - start) / bucketSec)
		if bi >= 0 && bi < nb {
			buckets[bi] += n
			if byCountry[bi] == nil {
				byCountry[bi] = map[string]int64{}
			}
			byCountry[bi][label] += n
		}
	}
	ips := make(map[string]*IPStat, len(perIP))
	for ip := range perIP {
		ips[ip] = s.ips[ip]
	}
	all := AllTime{Connections: s.total, IPs: len(s.ips), First: s.first, Last: s.last}
	cc := map[string]bool{}
	for _, st := range s.ips {
		if st.Geo != nil && st.Geo.CountryCode != "" {
			cc[st.Geo.CountryCode] = true
		}
	}
	all.Countries = len(cc)
	s.mu.RUnlock()

	names := map[string]string{}
	ipPerCC := map[string]int{}
	for ip, label := range ipCC {
		ipPerCC[label]++
		if st := ips[ip]; st != nil && st.Geo != nil && label != "unknown" {
			if _, ok := names[label]; !ok {
				names[label] = st.Geo.Country
			}
		}
	}
	names["unknown"] = "Неизвестно"
	names["private"] = "Частная сеть"
	names["loopback"] = "Loopback"
	names["reserved"] = "Служебные"

	timeline := make([]Bucket, nb)
	for i := range timeline {
		timeline[i] = Bucket{T: start + int64(i)*bucketSec, Total: buckets[i], By: byCountry[i]}
		if timeline[i].By == nil {
			timeline[i].By = map[string]int64{}
		}
	}
	sum := Summary{
		Generated: now, Range: name, From: from, To: now, BucketSec: bucketSec,
		Events: int(nEvents), Connections: conns, IPs: len(perIP), Countries: 0,
		LastHour: lastHour, Last24h: last24h, AllTime: all,
		TopCountries: topCountries(perCC, ipPerCC, names), TopIPs: topIPs(perIP, ips, 20),
		Timeline: timeline, Markers: markers(perIP, ips),
	}
	for _, c := range sum.TopCountries {
		if c.Code != "unknown" && c.Code != "private" && c.Code != "loopback" && c.Code != "reserved" {
			sum.Countries++
		}
	}
	return sum
}

func topCountries(perCC map[string]int64, ipPerCC map[string]int, names map[string]string) []CountryStat {
	out := make([]CountryStat, 0, len(perCC))
	for code, n := range perCC {
		out = append(out, CountryStat{Code: code, Name: names[code], Count: n, IPs: ipPerCC[code]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out
}

func topIPs(perIP map[string]int64, ips map[string]*IPStat, limit int) []TopIP {
	out := make([]TopIP, 0, len(perIP))
	for ip, n := range perIP {
		st := ips[ip]
		if st == nil {
			st = &IPStat{IP: ip}
		}
		out = append(out, TopIP{IPStat: st, InRange: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].InRange > out[j].InRange })
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func markers(perIP map[string]int64, ips map[string]*IPStat) []Marker {
	out := make([]Marker, 0, len(perIP))
	for ip, n := range perIP {
		st := ips[ip]
		if st == nil || st.Geo == nil || !st.Geo.HasCoords() {
			continue
		}
		out = append(out, Marker{IP: ip, Lat: st.Geo.Lat, Lon: st.Geo.Lon, Count: n, CC: st.Geo.CountryCode,
			Name: st.Geo.Country, City: st.Geo.City, Scope: st.Geo.Scope, Last: st.Last})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	if len(out) > 5000 {
		out = out[:5000]
	}
	return out
}
