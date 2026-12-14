#!/usr/bin/env bash
# geo-watch — установщик для Ubuntu/Debian (systemd).
#
#   sudo ./install.sh                                   собрать, установить как службу, запустить
#   sudo ./install.sh --listen 0.0.0.0:8080 --auth admin:пароль --enable-conntrack
#   sudo ./install.sh --no-build                        взять готовый ./geo-watch вместо сборки
#   sudo ./install.sh --no-start                        только установить файлы
#   sudo ./install.sh --uninstall                       удалить службу (данные и настройки остаются)
#   sudo ./install.sh --uninstall --purge               вместе с данными, настройками и пользователем
#
# Повторный запуск обновляет бинарник и юнит; /etc/default/geo-watch не перезаписывается
# (кроме явных --listen/--auth/--enable-conntrack/--args — тогда эти значения обновляются).
set -Eeuo pipefail

SERVICE=geo-watch
BIN_NAME=geo-watch
PREFIX=/usr/local
DATA_DIR=/var/lib/$SERVICE
CONF=/etc/default/$SERVICE
UNIT=/etc/systemd/system/$SERVICE.service
SRC_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

ROOT=
LISTEN=127.0.0.1:8080
AUTH=
ENABLE_CT=0
EXTRA_ARGS=
DO_BUILD=1
DO_START=1
UNINSTALL=0
PURGE=0
ASSUME_YES=0

log()  { printf '\033[1;32m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mВНИМАНИЕ:\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31mОШИБКА:\033[0m %s\n' "$*" >&2; exit 1; }
confirm() {
	[ "$ASSUME_YES" = 1 ] && return 0
	printf '%s [y/N] ' "$*"
	read -r r _ </dev/tty
	[ "$r" = y ] || [ "$r" = Y ] || [ "$r" = да ] || [ "$r" = Да ]
}

usage() {
	sed -n '2,13p' "$0" | sed -e 's/^# \{0,1\}//'
	cat <<'EOF'

Параметры:
  --listen ADDR        адрес отчёта (по умолчанию 127.0.0.1:8080; 0.0.0.0:8080 — из сети)
  --auth USER:PASS     логин:пароль для отчёта
  --enable-conntrack   включить отслеживание conntrack пустым nft-правилом (нужен на машине без фаервола)
  --args "..."         дополнительные флаги geo-watch
  --no-build           не собирать, взять готовый ./geo-watch
  --no-start           не запускать и не включать службу
  --root DIR           разложить файлы под DIR (для сборки пакета), без пользователя и systemd
  --uninstall          удалить службу
  --purge              с --uninstall: удалить также данные, настройки и пользователя
  -y, --yes            не задавать вопросов
  -h, --help
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
		--listen)          LISTEN=${2:?}; shift 2 ;;
		--auth)            AUTH=${2:?}; shift 2 ;;
		--args)            EXTRA_ARGS=${2:?}; shift 2 ;;
		--enable-conntrack) ENABLE_CT=1; shift ;;
		--no-build)        DO_BUILD=0; shift ;;
		--no-start)        DO_START=0; shift ;;
		--root)            ROOT=${2:?}; DO_START=0; shift 2 ;;
		--uninstall)       UNINSTALL=1; shift ;;
		--purge)           PURGE=1; shift ;;
		-y|--yes)          ASSUME_YES=1; shift ;;
		-h|--help)         usage; exit 0 ;;
		*)                 usage >&2; die "неизвестный параметр: $1" ;;
	esac
done

STAGING=0
[ -n "$ROOT" ] && STAGING=1
R() { printf '%s%s' "$ROOT" "$1"; }

need_root() {
	if [ "$STAGING" = 0 ] && [ "$(id -u)" != 0 ]; then
		die "запустите от root: sudo ./install.sh"
	fi
	if [ "$STAGING" = 0 ] && [ ! -d /run/systemd/system ]; then
		die "systemd не является системой инициализации — установите вручную (README.md)"
	fi
}

# ---------------------------------------------------------------------------
# Удаление
# ---------------------------------------------------------------------------
uninstall() {
	need_root
	if [ "$STAGING" = 0 ]; then
		if [ -e "$UNIT" ] || systemctl list-unit-files "$SERVICE.service" 2>/dev/null | grep -q "^$SERVICE.service"; then
			log "Останавливаю $SERVICE"
			systemctl disable --now "$SERVICE" >/dev/null 2>&1 || true
		fi
	fi
	rm -f -- "$(R "$UNIT")" "$(R "$PREFIX/bin/$BIN_NAME")" "$(R "$PREFIX/share/doc/$SERVICE/README.md")"
	if [ "$STAGING" = 0 ]; then
		systemctl daemon-reload
		systemctl reset-failed "$SERVICE" >/dev/null 2>&1 || true
	fi
	if [ "$PURGE" = 1 ]; then
		confirm "Удалить данные ($DATA_DIR), настройки ($CONF) и пользователя $SERVICE?" || {
			log "Служба удалена, данные сохранены"; return
		}
		rm -rf -- "$(R "$DATA_DIR")"
		rm -f -- "$(R "$CONF")"
		if [ "$STAGING" = 0 ] && getent passwd "$SERVICE" >/dev/null; then
			deluser --system "$SERVICE" >/dev/null 2>&1 || userdel "$SERVICE" >/dev/null 2>&1 || true
			getent group "$SERVICE" >/dev/null && delgroup --system "$SERVICE" >/dev/null 2>&1 || true
		fi
		log "Удалено полностью"
	else
		log "Служба удалена. Данные: $DATA_DIR (удалить: --uninstall --purge)"
	fi
}

# ---------------------------------------------------------------------------
# Сборка
# ---------------------------------------------------------------------------
build_binary() {
	local out bin ver
	out=$(mktemp -d) || die "mktemp"
	bin="$out/$BIN_NAME"
	# safe.directory: скрипт запускается через sudo из репозитория, принадлежащего другому пользователю.
	ver=$(git -c safe.directory='*' -C "$SRC_DIR" describe --tags --always --dirty 2>/dev/null || date +%Y.%m.%d)
	log "Собираю geo-watch $ver (CGO_ENABLED=0, статический бинарник)"
	# -buildvcs=false: `go build` от root в чужом репозитории не смог бы опросить git.
	( cd "$SRC_DIR" && CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags "-s -w -X main.version=$ver" -o "$bin" . ) \
		|| die "сборка не удалась. Положите готовый бинарник ./geo-watch рядом с install.sh и запустите с --no-build"
	printf '%s' "$bin"
}

pick_binary() {
	if [ "$DO_BUILD" = 1 ]; then
		if command -v go >/dev/null 2>&1; then
			BIN_SRC=$(build_binary)
			OWN_TMP=1
			return
		fi
		warn "Go не найден — беру готовый ./geo-watch (установите golang-go для сборки из исходников)"
	fi
	[ -x "$SRC_DIR/$BIN_NAME" ] || die "нет ни Go, ни готового ./$BIN_NAME"
	BIN_SRC="$SRC_DIR/$BIN_NAME"
}

# ---------------------------------------------------------------------------
# Установка
# ---------------------------------------------------------------------------
write_config() {
	local args="-listen $LISTEN"
	if [ "$ENABLE_CT" = 1 ]; then args="$args -enable-conntrack"; fi
	if [ -n "$EXTRA_ARGS" ]; then args="$args $EXTRA_ARGS"; fi
	{
		echo "# geo-watch — параметры службы. Создано install.sh $(date +%Y-%m-%d)."
		echo "# Документация и примеры: $(R "$PREFIX/share/doc/$SERVICE/README.md")"
		echo "# После изменения: sudo systemctl restart $SERVICE"
		echo ""
		echo "GEO_WATCH_ARGS=\"$args\""
		echo "GEO_WATCH_AUTH='$AUTH'"
	} >"$CONF_TMP"
	chmod 0600 "$CONF_TMP" # в файле пароль — читать его может только root
	mv -f "$CONF_TMP" "$(R "$CONF")"
	log "Настройки: $(R "$CONF")"
}

http_status() { # host port [user:pass] -> первая строка ответа
	local host=$1 port=$2 cred=${3:-} auth=
	exec 3<>"/dev/tcp/$host/$port" 2>/dev/null || return 1
	if [ -n "$cred" ]; then
		auth="Authorization: Basic $(printf '%s' "$cred" | base64 -w0)"$'\r\n'
	fi
	printf 'GET /api/status HTTP/1.0\r\nHost: %s\r\n%s\r\n' "$host" "$auth" >&3
	IFS= read -t 3 -r line <&3 || line=
	printf '%s' "$line" | tr -d '\r'
	exec 3>&- 3<&-
}

# Адрес и пароль для проверки берём из фактического конфига, а не из значений
# по умолчанию: при повторной установке без флагов файл не перезаписывается.
load_effective_config() {
	[ -e "$(R "$CONF")" ] || return 0
	local args auth_
	eval "$(grep -E '^GEO_WATCH_(ARGS|AUTH)=' "$(R "$CONF")" | sed 's/^/local /')"
	args=${GEO_WATCH_ARGS:-}
	auth_=${GEO_WATCH_AUTH:-}
	[ -n "$args" ] || return 0
	set -- $args
	while [ $# -gt 0 ]; do
		case "$1" in
			-listen) [ $# -ge 2 ] && LISTEN=$2 ;;
			-enable-conntrack) CT_IN_CONFIG=1 ;;
		esac
		shift
	done
	[ -z "$AUTH" ] && [ -n "$auth_" ] && AUTH=$auth_
	return 0
}

install_service() {
	need_root
	pick_binary

	# Пользователь и каталог данных.
	if [ "$STAGING" = 0 ]; then
		if ! getent group "$SERVICE" >/dev/null; then
			log "Создаю группу $SERVICE"
			addgroup --system "$SERVICE"
		fi
		if ! getent passwd "$SERVICE" >/dev/null; then
			log "Создаю системного пользователя $SERVICE (без входа в систему)"
			adduser --system --ingroup "$SERVICE" --no-create-home --home-dir "$DATA_DIR" \
				--shell /usr/sbin/nologin --gecos "geo-watch service" "$SERVICE"
		fi
		install -d -m 0750 -o "$SERVICE" -g "$SERVICE" "$DATA_DIR"
		# Если раньше служба работала от root — исправляем владельца старых файлов журнала.
		chown -R "$SERVICE:$SERVICE" "$DATA_DIR"
	else
		install -d -m 0755 "$ROOT"
		install -d -m 0750 "$(R "$DATA_DIR")"
	fi

	# Бинарник, юнит, документация.
	log "Устанавливаю файлы"
	install -d -m 0755 "$(R "$PREFIX/bin")" "$(R "$PREFIX/share/doc/$SERVICE")" "$(R /etc/default)"
	install -d -m 0755 "$(R /etc/systemd/system)"
	install -m 0755 "$BIN_SRC" "$(R "$PREFIX/bin/$BIN_NAME")"
	install -m 0644 "$SRC_DIR/packaging/geo-watch.service" "$(R "$UNIT")"
	install -m 0644 "$SRC_DIR/README.md" "$(R "$PREFIX/share/doc/$SERVICE/README.md")"
	if [ "$OWN_TMP" = 1 ]; then rm -rf -- "$(dirname -- "$BIN_SRC")"; fi

	# Настройки: существующий файл обновляем только если явно задали параметры.
	CONF_TMP=$(mktemp) || die "mktemp"
	if [ -e "$(R "$CONF")" ] && [ "$SET_EXPLICIT" = 0 ]; then
		rm -f "$CONF_TMP"
		log "$(R "$CONF") уже существует — оставляю как есть"
	else
		write_config
	fi

	if [ "$STAGING" = 1 ]; then
		log "Файлы разложены под $ROOT (без регистрации службы)"
		return
	fi

	log "Регистрирую службу $SERVICE"
	systemctl daemon-reload
	systemctl enable "$SERVICE" >/dev/null 2>&1
	[ "$DO_START" = 1 ] || { log "Установлено без запуска (запуск: systemctl start $SERVICE)"; return; }

	systemctl restart "$SERVICE"
	load_effective_config
	health_check
}

health_check() {
	local host=${LISTEN%:*} port=${LISTEN##*:} i line
	case "$host" in
		"" | 0.0.0.0 | "[::]" | "::" | \[::\]) host=127.0.0.1 ;;
		\[*\]) host=${host#[}; host=${host%]} ;;
	esac
	printf 'Ожидаю отчёт на http://%s:%s ' "$host" "$port"
	for i in $(seq 1 15); do
		if line=$(http_status "$host" "$port" "$AUTH" 2>/dev/null) && [[ $line == *" 200 "* ]]; then
			echo " OK"
			print_backend "$host" "$port"
			return 0
		fi
		printf '.'
		sleep 1
	done
	echo " НЕ ЗАПУСТИЛСЯ"
	echo "--- journalctl -u $SERVICE -n 30 ---" >&2
	journalctl -u "$SERVICE" -n 30 --no-pager >&2 || true
	die "служба не отвечает. Проверьте journalctl -u $SERVICE"
}

print_backend() {
	local body backend
	body=$(curl -fsS --max-time 3 ${AUTH:+-u "$AUTH"} "http://$1:$2/api/status" 2>/dev/null) || body=
	backend=$(printf '%s' "$body" | sed -n 's/.*"backend":"\([a-z]*\)".*/\1/p')
	case "$backend" in
		conntrack) log "Источник событий: conntrack (реальное время, все протоколы)" ;;
		proc)
			if [ "$CT_IN_CONFIG" = 1 ]; then
				warn "Источник событий: proc (опрос /proc, только TCP) — включить conntrack не удалось, подробности: journalctl -u $SERVICE"
			else
				warn "Источник событий: proc (опрос /proc, только TCP). Для conntrack: sudo ./install.sh --enable-conntrack"
			fi ;;
		*) log "Запущен" ;;
	esac
	if [ -n "$AUTH" ]; then
		log "Отчёт: http://$LISTEN  (логин ${AUTH%%:*})"
	else
		log "Отчёт: http://$LISTEN  (только с этой машины; из сети: --listen 0.0.0.0:$2 --auth логин:пароль)"
	fi
	log "Журнал службы: journalctl -u $SERVICE -f   Настройки: $CONF"
	log "Терминальный интерфейс: geo-watch tui"
}

# ---------------------------------------------------------------------------
SET_EXPLICIT=0
CT_IN_CONFIG=0
OWN_TMP=0
BIN_SRC=
CONF_TMP=
if [ "$LISTEN" != 127.0.0.1:8080 ] || [ -n "$AUTH$EXTRA_ARGS" ] || [ "$ENABLE_CT" = 1 ]; then
	SET_EXPLICIT=1
fi
case "$AUTH" in
	*\'*) die "в пароле нельзя использовать одинарную кавычку" ;;
	?*:*?) ;;
	?*) die "--auth должен быть в виде логин:пароль" ;;
esac
if [ "$DO_BUILD" = 1 ] && [ ! -f "$SRC_DIR/go.mod" ]; then DO_BUILD=0; fi

if [ "$UNINSTALL" = 1 ]; then
	uninstall
else
	install_service
fi
