package capture

import (
	"context"
	"testing"
	"time"
)

// TestConntrackStart проверяет, что подписка либо работает, либо быстро
// возвращает понятную ошибку (без root — EPERM), но не зависает.
func TestConntrackStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := &ConntrackCap{Opts: &Options{Protos: map[string]bool{"tcp": true}}, Local: NewLocalAddrs()}
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx, func(Event) {}) }()
	select {
	case err := <-done:
		t.Logf("Run завершился: %v", err)
	case <-ctx.Done():
		t.Fatal("Run не завершился за 5 секунд после отмены контекста")
	}
}

func TestParseProcAddr(t *testing.T) {
	cases := map[string]string{
		"0100007F:7774":                         "127.0.0.1:30580",
		"00000000:0016":                         "0.0.0.0:22",
		"0000000000000000FFFF000004030201:1F90": "1.2.3.4:8080", // ::ffff:1.2.3.4 в tcp6
		"00000000000000000000000001000000:0035": "[::1]:53",
	}
	for in, want := range cases {
		got, err := parseProcAddr(in)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got.String() != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}

func TestSinkCoalesces(t *testing.T) {
	var got []Event
	s := NewSink(func(e Event) { got = append(got, e) }, 50*time.Millisecond)
	for i := 0; i < 5; i++ {
		s.Add(Event{Proto: "tcp", SrcIP: "1.2.3.4", DstIP: "10.0.0.1", DstPort: uint16(80 + i)})
	}
	s.Add(Event{Proto: "tcp", SrcIP: "5.6.7.8", DstIP: "10.0.0.1", DstPort: 22})
	time.Sleep(120 * time.Millisecond)
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2: %+v", len(got), got)
	}
	if got[0].SrcIP == "5.6.7.8" {
		got[0], got[1] = got[1], got[0]
	}
	if got[0].Count != 5 || len(got[0].Ports) != 4 {
		t.Errorf("coalesced event: count=%d ports=%v", got[0].Count, got[0].Ports)
	}
}
