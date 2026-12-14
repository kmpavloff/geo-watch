package geo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"time"
)

// IPAPI — бесплатный ip-api.com: до 100 адресов в пакете, 15 пакетов в минуту,
// только HTTP. Параметр lang даёт названия стран/городов на нужном языке.
type IPAPI struct {
	Client *http.Client
	Lang   string
}

type ipapiRecord struct {
	Status      string  `json:"status"`
	Message     string  `json:"message"`
	Country     string  `json:"country"`
	CountryCode string  `json:"countryCode"`
	Region      string  `json:"regionName"`
	City        string  `json:"city"`
	Lat         float64 `json:"lat"`
	Lon         float64 `json:"lon"`
	TZ          string  `json:"timezone"`
	ISP         string  `json:"isp"`
	Org         string  `json:"org"`
	AS          string  `json:"as"`
	Query       string  `json:"query"`
}

func (p *IPAPI) Name() string { return "ip-api" }

func (p *IPAPI) Batch(ctx context.Context, ips []netip.Addr) ([]*Location, error) {
	if len(ips) == 0 {
		return nil, nil
	}
	if len(ips) > 100 {
		ips = ips[:100]
	}
	req := make([]map[string]string, len(ips))
	for i, ip := range ips {
		req[i] = map[string]string{"query": ip.Unmap().String()}
	}
	body, _ := json.Marshal(req)
	url := "http://ip-api.com/batch?fields=status,message,country,countryCode,regionName,city,lat,lon,timezone,isp,org,as,query"
	if p.Lang != "" && p.Lang != "en" {
		url += "&lang=" + p.Lang
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("User-Agent", "geo-watch/1.0")

	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return nil, ErrRateLimited
	}
	if resp.StatusCode != http.StatusOK {
		// Ошибка на весь пакет приходит как единый JSON-объект.
		var single ipapiRecord
		if json.Unmarshal(data, &single) == nil && single.Message != "" {
			return nil, fmt.Errorf("ip-api: %s (HTTP %d)", single.Message, resp.StatusCode)
		}
		return nil, fmt.Errorf("ip-api: HTTP %d", resp.StatusCode)
	}
	var records []ipapiRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, fmt.Errorf("ip-api: разбор ответа: %w", err)
	}
	now := time.Now()
	out := make([]*Location, 0, len(records))
	for _, r := range records {
		ip, err := netip.ParseAddr(r.Query)
		if err != nil {
			continue
		}
		loc := &Location{IP: ip.Unmap().String(), Scope: "public", Source: "ip-api", CheckedAt: now}
		if r.Status == "success" {
			loc.Country, loc.CountryCode, loc.Region, loc.City = r.Country, r.CountryCode, r.Region, r.City
			loc.Lat, loc.Lon, loc.TZ = r.Lat, r.Lon, r.TZ
			loc.ISP, loc.Org, loc.AS = r.ISP, r.Org, r.AS
		}
		out = append(out, loc)
	}
	return out, nil
}

var ErrRateLimited = errors.New("ip-api: превышен лимит запросов")
