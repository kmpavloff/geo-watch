package store

import (
	"path/filepath"
	"testing"
	"time"

	"geo-watch/internal/capture"
	"geo-watch/internal/geo"
)

func testOpts(dir string) Options {
	return Options{Dir: dir, Retention: time.Hour, MaxEvents: 100, SnapshotEvery: time.Hour, JournalMaxSize: 1 << 20}
}

func newTestStore(t *testing.T, dir string) *Store {
	t.Helper()
	svc := geo.NewService(nil, filepath.Join(dir, "geo-cache.json"), nil)
	st, err := Open(testOpts(dir), svc, nil)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestAddAndQuery(t *testing.T) {
	st := newTestStore(t, t.TempDir())
	defer st.Close()
	ev := st.Add(capture.Event{Proto: "tcp", SrcIP: "8.8.8.8", SrcPort: 1234, DstIP: "10.0.0.1", DstPort: 22, Count: 1})
	if ev.ID != 1 {
		t.Fatalf("id=%d", ev.ID)
	}
	st.Add(capture.Event{Proto: "tcp", SrcIP: "8.8.8.8", SrcPort: 1235, DstIP: "10.0.0.1", DstPort: 443, Count: 3})
	st.Add(capture.Event{Proto: "tcp", SrcIP: "192.168.1.5", DstIP: "10.0.0.1", DstPort: 22, Process: "sshd"})
	st.SetLocation(&geo.Location{IP: "8.8.8.8", Scope: "public", Country: "США", CountryCode: "US", Lat: 37.75, Lon: -122.4})

	sum := st.Summary("24h", 24*time.Hour)
	if sum.Connections != 5 || sum.Events != 3 || sum.IPs != 2 || sum.Countries != 1 {
		t.Errorf("summary: %+v", sum)
	}
	if len(sum.Markers) != 1 || sum.Markers[0].IP != "8.8.8.8" || sum.Markers[0].Count != 4 {
		t.Errorf("markers: %+v", sum.Markers)
	}
	if len(sum.Timeline) == 0 || sum.Timeline[len(sum.Timeline)-1].Total != 5 {
		t.Errorf("timeline: %+v", sum.Timeline[len(sum.Timeline)-1])
	}

	// Фильтры.
	list, total := st.Events(Filter{Limit: 10})
	if total != 3 || len(list) != 3 || list[0].SrcIP != "192.168.1.5" {
		t.Errorf("events: total=%d list=%+v", total, list)
	}
	if list[2].Geo == nil || list[2].Geo.CountryCode != "US" {
		t.Errorf("geo not attached: %+v", list[2].Geo)
	}
	_, total = st.Events(Filter{Limit: 10, Q: "ссх"}) // нет совпадений
	if total != 0 {
		t.Errorf("q mismatch: %d", total)
	}
	_, total = st.Events(Filter{Limit: 10, Q: "ssh"})
	if total != 1 {
		t.Errorf("q by process: %d", total)
	}
	_, total = st.Events(Filter{Limit: 10, Scope: "private"})
	if total != 1 {
		t.Errorf("scope private: %d", total)
	}
	_, total = st.Events(Filter{Limit: 1, Offset: 1})
	if total != 3 {
		t.Errorf("offset keeps total: %d", total)
	}
}

func TestPersistence(t *testing.T) {
	dir := t.TempDir()
	st := newTestStore(t, dir)
	for i := 0; i < 150; i++ {
		st.Add(capture.Event{Proto: "tcp", SrcIP: "1.2.3.4", DstIP: "10.0.0.1", DstPort: uint16(1000 + i), Count: 2})
	}
	st.Add(capture.Event{Proto: "udp", SrcIP: "5.6.7.8", DstIP: "10.0.0.1", DstPort: 53})
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2 := newTestStore(t, dir)
	defer st2.Close()
	ips := st2.SortedIPs()
	if len(ips) != 2 || ips[0].IP != "1.2.3.4" || ips[0].Count != 300 {
		t.Fatalf("ips after reload: %+v", ips)
	}
	events, _ := st2.Counts()
	if events > 100 || events < 90 { // MaxEvents=100, старые отброшены с запасом 10%
		t.Errorf("events after reload: %d", events)
	}
	// Новые события получают id продолжением.
	ev := st2.Add(capture.Event{Proto: "tcp", SrcIP: "9.9.9.9", DstIP: "10.0.0.1", DstPort: 22})
	if ev.ID != 152 {
		t.Errorf("next id: %d", ev.ID)
	}
	sum := st2.Summary("24h", 24*time.Hour)
	if sum.AllTime.Connections != 302 {
		t.Errorf("allTime after reload: %+v", sum.AllTime)
	}

	// Вторая перезагрузка: снимок + дозапись журнала не должны удвоить агрегаты.
	st2.Close()
	st3 := newTestStore(t, dir)
	defer st3.Close()
	if ips := st3.SortedIPs(); ips[0].Count != 300 || len(ips) != 3 {
		t.Errorf("ips after second reload: %+v", ips)
	}
	if st3.total != 302 {
		t.Errorf("total after second reload: %d", st3.total)
	}
}

func TestSubscription(t *testing.T) {
	st := newTestStore(t, t.TempDir())
	defer st.Close()
	ch, cancel := st.Subscribe()
	defer cancel()
	st.Add(capture.Event{Proto: "tcp", SrcIP: "8.8.8.8", DstIP: "10.0.0.1", DstPort: 22})
	select {
	case m := <-ch:
		if m.Type != "event" || m.Event.SrcIP != "8.8.8.8" {
			t.Errorf("msg: %+v", m)
		}
	case <-time.After(time.Second):
		t.Fatal("no message")
	}
}
