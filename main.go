// geo-watch — фоновый монитор входящих соединений Linux с геолокацией и
// живым HTML-отчётом.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"geo-watch/internal/capture"
	"geo-watch/internal/geo"
	"geo-watch/internal/report"
	"geo-watch/internal/store"
	"geo-watch/internal/tui"
)

var version = "1.0.0"

func main() {
	log.SetFlags(log.LstdFlags)
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "geo-watch %s — монитор входящих соединений Linux\n\n", version)
		fmt.Fprint(out, "Запуск демона:\n  geo-watch [флаги]\n\n")
		fmt.Fprint(out, "Терминальный интерфейс к работающему демону (статистика, журнал, управление службой):\n")
		fmt.Fprint(out, "  geo-watch tui [-server 127.0.0.1:8080] [-auth логин:пароль] [-unit geo-watch]\n\n")
		fmt.Fprint(out, "Флаги демона:\n")
		flag.PrintDefaults()
	}
	if len(os.Args) > 1 && os.Args[1] == "tui" {
		if err := runTUI(os.Args[2:]); err != nil {
			log.Fatalf("tui: %v", err)
		}
		return
	}
	var (
		listen    = flag.String("listen", "127.0.0.1:8080", "адрес HTTP-отчёта")
		dataDir   = flag.String("data", "./data", "каталог журнала, снимка и кэша геолокации")
		capMode   = flag.String("capture", "auto", "источник событий: auto, conntrack или proc")
		poll      = flag.Duration("poll", time.Second, "интервал опроса /proc/net/tcp (для -capture proc)")
		protos    = flag.String("proto", "tcp,udp,icmp", "протоколы для conntrack через запятую")
		ports     = flag.String("ports", "", "следить только за этими локальными портами (через запятую)")
		ignore    = flag.String("ignore", "", "игнорировать источники: CIDR через запятую")
		loopback  = flag.Bool("include-loopback", false, "учитывать соединения через loopback")
		outgoing  = flag.Bool("include-outgoing", false, "учитывать и исходящие соединения (conntrack)")
		enableCT  = flag.Bool("enable-conntrack", false, "включить отслеживание conntrack пустым nftables-правилом, если ядро его не ведёт")
		geoMode   = flag.String("geo", "ip-api", "геолокация: ip-api (онлайн), mmdb (офлайн), none")
		geoDB     = flag.String("geo-db", "", "путь к GeoLite2-City.mmdb (для -geo mmdb)")
		geoLang   = flag.String("geo-lang", "ru", "язык названий стран и городов (ru, en, de…)")
		retention = flag.Duration("retention", 30*24*time.Hour, "сколько хранить детальные события")
		maxEvents = flag.Int("max-events", 200000, "максимум событий в памяти")
		maxIPs    = flag.Int("max-ips", 50000, "максимум адресов в сводной статистике")
		journalMB = flag.Int("journal-max-mb", 128, "ротация events.jsonl при достижении размера")
		auth      = flag.String("auth", "", "user:pass для доступа к отчёту (Basic Auth)")
		showVer   = flag.Bool("version", false, "показать версию и выйти")
	)
	flag.Parse()
	if *showVer {
		fmt.Println("geo-watch", version)
		return
	}
	if *capMode != "auto" && *capMode != "conntrack" && *capMode != "proc" {
		log.Fatalf("неизвестный -capture: %s", *capMode)
	}
	// Пароль удобнее держать в EnvironmentFile отдельно от GEO_WATCH_ARGS:
	// пробелы и кавычки в -auth через $GEO_WATCH_ARGS в systemd не передать.
	if *auth == "" {
		*auth = os.Getenv("GEO_WATCH_AUTH")
	}

	opts := &capture.Options{
		Protos:          capture.ParseCSV(*protos),
		Ports:           parsePorts(*ports),
		IncludeLoopback: *loopback,
		IncludeOutgoing: *outgoing,
	}
	for _, c := range strings.Split(*ignore, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		p, err := netip.ParsePrefix(c)
		if err != nil {
			log.Fatalf("bad CIDR in -ignore %q: %v", c, err)
		}
		opts.Ignore = append(opts.Ignore, p)
	}

	// Геолокация.
	var provider geo.Provider
	switch *geoMode {
	case "ip-api":
		provider = &geo.IPAPI{Lang: *geoLang}
	case "mmdb":
		if *geoDB == "" {
			log.Fatal("-geo mmdb требует -geo-db /path/to/GeoLite2-City.mmdb")
		}
		m, err := geo.OpenMMDB(*geoDB, *geoLang)
		if err != nil {
			log.Fatal(err)
		}
		provider = m
	case "none":
	default:
		log.Fatalf("неизвестный -geo: %s", *geoMode)
	}
	geoSvc := geo.NewService(provider, filepath.Join(*dataDir, "geo-cache.json"), log.Default())

	// Журнал.
	st, err := store.Open(store.Options{
		Dir:            *dataDir,
		Retention:      *retention,
		MaxEvents:      *maxEvents,
		MaxIPs:         *maxIPs,
		SnapshotEvery:  5 * time.Minute,
		JournalMaxSize: int64(*journalMB) << 20,
	}, geoSvc, log.Default())
	if err != nil {
		log.Fatalf("journal: %v", err)
	}
	geoSvc.OnResolve = st.SetLocation
	if locs, err := geoSvc.Load(); err != nil {
		log.Printf("geo: кэш не прочитан: %v", err)
	} else {
		st.SeedGeo(locs)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	sink := capture.NewSink(func(ev capture.Event) { st.Add(ev) }, time.Second)
	local := capture.NewLocalAddrs()
	procs := capture.NewProcResolver()
	go local.Run(ctx)
	go procs.Run(ctx)
	go st.Run(ctx)
	go geoSvc.Run(ctx)

	// HTTP-отчёт.
	srv := &report.Server{
		Store: st,
		Geo:   geoSvc,
		Info: report.Info{
			Version: version, Started: time.Now(), Geo: providerName(provider),
			DataDir: *dataDir, Capture: *capMode, Args: maskedArgs(os.Args),
		},
		Auth: *auth,
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen %s: %v", *listen, err)
	}
	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http: %v", err)
		}
	}()
	log.Printf("geo-watch %s: отчёт на http://%s  (данные: %s, геолокация: %s)",
		version, probeAddr(*listen), *dataDir, providerName(provider))

	ct := &capture.ConntrackCap{Opts: opts, Local: local}
	pc := capture.ProcCap{Interval: *poll, Opts: opts, Procs: procs, Log: log.Default()}
	ownNft := false
	if *enableCT && *capMode != "proc" {
		created, err := capture.EnsureConntrack()
		switch {
		case err != nil:
			log.Printf("nftables: не удалось включить conntrack: %v", err)
		case created:
			ownNft = true
			log.Printf("nftables: добавлено правило geo_watch/ct_enable — ядро ведёт conntrack")
		default:
			log.Printf("nftables: правило geo_watch/ct_enable уже есть — ядро ведёт conntrack")
		}
	}
	go supervise(ctx, *capMode, ct, pc, sink, func() error { return probe(probeAddr(*listen)) }, srv.SetBackend)

	<-ctx.Done()
	log.Printf("остановка…")
	_ = httpSrv.Close()
	stop()
	sink.Flush()
	_ = st.Close()
	_ = geoSvc.Save()
	if ownNft {
		if err := capture.ReleaseConntrack(); err != nil {
			log.Printf("nftables: %v", err)
		}
	}
	log.Printf("сохранено, выход")
}

// supervise выбирает источник событий: пробует conntrack, проверяет, что события
// действительно приходят (соединение к собственному HTTP-порту), иначе
// переключается на опрос /proc.
func supervise(ctx context.Context, mode string, ct *capture.ConntrackCap, pc capture.ProcCap,
	sink *capture.Sink, probe func() error, setBackend func(string)) {
	startProc := func(reason string) {
		if ctx.Err() != nil {
			return
		}
		if reason != "" {
			log.Printf("%s — использую опрос /proc/net/tcp (только TCP)", reason)
		}
		setBackend("proc")
		if err := pc.Run(ctx, sink.Add); err != nil && ctx.Err() == nil {
			log.Fatalf("proc: %v", err)
		}
	}
	if mode == "proc" {
		startProc("")
		return
	}
	ctCtx, cancel := context.WithCancel(ctx)
	errc := make(chan error, 1)
	probes := make(chan struct{}, 1)
	ct.Any = func() {
		select {
		case probes <- struct{}{}:
		default:
		}
	}
	go func() { errc <- ct.Run(ctCtx, sink.Add) }()
	select {
	case err := <-errc:
		cancel()
		if ctx.Err() != nil {
			return
		}
		log.Printf("conntrack: %v", err)
		if mode == "conntrack" {
			os.Exit(1)
		}
		startProc("conntrack недоступен (нужен root/CAP_NET_ADMIN)")
		return
	case <-time.After(300 * time.Millisecond):
	}
	if mode == "auto" {
		if err := probe(); err == nil {
			select {
			case <-probes:
			case <-time.After(3 * time.Second):
				cancel()
				<-errc
				startProc("conntrack не выдаёт событий")
				return
			}
		}
	}
	setBackend("conntrack")
	log.Printf("источник событий: conntrack (netlink, реальное время)")
	err := <-errc
	cancel()
	if ctx.Err() == nil {
		log.Printf("conntrack: %v", err)
		if mode == "conntrack" {
			os.Exit(1)
		}
		startProc("conntrack остановлен")
	}
}

// probe открывает соединение к собственному слушателю — для самопроверки.
func probe(addr string) error {
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return err
	}
	_ = c.Close()
	return nil
}

func probeAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		return "127.0.0.1:" + port
	}
	return net.JoinHostPort(host, port)
}

func parsePorts(s string) map[uint16]bool {
	m := map[uint16]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		if n, err := strconv.Atoi(f); err == nil && n > 0 && n < 65536 {
			m[uint16(n)] = true
		} else if f != "" {
			log.Fatalf("bad port %q in -ports", f)
		}
	}
	return m
}

// maskedArgs возвращает аргументы запуска без значения -auth/-auth=…
// (показываются в /api/status и TUI).
func maskedArgs(args []string) []string {
	out := make([]string, 0, len(args))
	redact := false
	for _, a := range args {
		switch {
		case redact:
			a = "***"
			redact = false
		case a == "-auth":
			redact = true
		case strings.HasPrefix(a, "-auth="):
			a = "-auth=***"
		}
		out = append(out, a)
	}
	return out
}

// runTUI — подкоманда `geo-watch tui`: терминальный интерфейс к демону.
func runTUI(args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	server := fs.String("server", os.Getenv("GEO_WATCH_URL"), "адрес демона (по умолчанию 127.0.0.1:8080)")
	auth := fs.String("auth", os.Getenv("GEO_WATCH_AUTH"), "логин:пароль демона (или переменная GEO_WATCH_AUTH)")
	unit := fs.String("unit", "geo-watch", "имя службы systemd")
	conf := fs.String("config", "", "файл настроек службы (по умолчанию /etc/default/<unit>)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !isTerminal() {
		return errors.New("tui нужно запускать в интерактивном терминале")
	}
	return tui.Run(tui.Options{Server: *server, Auth: *auth, Unit: *unit, Config: *conf})
}

// isTerminal проверяет, что stdin/stdout подключены к терминалу.
func isTerminal() bool {
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		st, err := f.Stat()
		if err != nil || st.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

func providerName(p geo.Provider) string {
	if p == nil {
		return "none"
	}
	return p.Name()
}
