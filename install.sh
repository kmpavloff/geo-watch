#!/usr/bin/env bash
# geo-watch — установщик для Ubuntu/Debian (systemd).
#
# Скачивает готовый дистрибутив с https://geo-watch.4qube.ru и ставит его как службу:
#
#   curl -fsSL https://geo-watch.4qube.ru/install.sh | sudo bash
#
# Все варианты запуска: install.sh -h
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
SRC_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]:-$0}")" && pwd)
DIST_SITE=https://geo-watch.4qube.ru

ROOT=
LISTEN=127.0.0.1:8080
AUTH=
ENABLE_CT=0
EXTRA_ARGS=
DO_START=1
UNINSTALL=0
PURGE=0
ASSUME_YES=0
DIST_URL=$DIST_SITE
DIST_VERSION=
LOCAL=0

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
	cat <<'EOF'
install.sh — ставит geo-watch как службу systemd, скачивая готовый дистрибутив.

  install.sh                                     последняя версия с https://geo-watch.4qube.ru
  install.sh --version v1.2.0                    конкретная версия
  install.sh --url https://зеркало                другой сайт дистрибутива
  install.sh --local                             не скачивать: взять ./geo-watch, packaging/ и README.md
                                                рядом со скриптом (распакованный архив или make build)
  install.sh --listen 0.0.0.0:8080 --auth admin:пароль --enable-conntrack
  install.sh --no-start                          только установить файлы
  install.sh --root DIR                          разложить файлы под DIR (для сборки пакета), без systemd
  install.sh --uninstall                         удалить службу
  install.sh --uninstall --purge                 вместе с данными, настройками и пользователем

Параметры:
  --version VER        версия дистрибутива (по умолчанию — последняя)
  --url URL            сайт дистрибутива (по умолчанию https://geo-watch.4qube.ru)
  --local              взять ./geo-watch, packaging/ и README.md рядом со скриптом, не скачивать
  --listen ADDR        адрес отчёта (по умолчанию 127.0.0.1:8080; 0.0.0.0:8080 — из сети)
  --auth USER:PASS     логин:пароль для отчёта
  --enable-conntrack   включить отслеживание conntrack пустым nft-правилом (нужен на машине без фаервола)
  --args "..."         дополнительные флаги geo-watch
  --no-start           не запускать и не включать службу
  --root DIR           разложить файлы под DIR, без пользователя и systemd
  --uninstall          удалить службу
  --purge              с --uninstall: удалить также данные, настройки и пользователя
  -y, --yes            не задавать вопросов
  -h, --help

При запуске из потока параметры идут после «-s --»:
  curl -fsSL https://geo-watch.4qube.ru/install.sh | sudo bash -s -- --listen 0.0.0.0:8080 --auth admin:пароль
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
		--version)         DIST_VERSION=${2:?}; shift 2 ;;
		--url)             DIST_URL=${2:?}; shift 2 ;;
		--local)           LOCAL=1; shift ;;
		--listen)          LISTEN=${2:?}; shift 2 ;;
		--auth)            AUTH=${2:?}; shift 2 ;;
		--args)            EXTRA_ARGS=${2:?}; shift 2 ;;
		--enable-conntrack) ENABLE_CT=1; shift ;;
		--no-start)        DO_START=0; shift ;;
		--root)            ROOT=${2:?}; DO_START=0; shift 2 ;;
		--uninstall)       UNINSTALL=1; shift ;;
		--purge)           PURGE=1; shift ;;
		-y|--yes)          ASSUME_YES=1; shift ;;
		-h|--help)         usage; exit 0 ;;
		*)                 usage >&2; die "неизвестный параметр: $1" ;;
	esac
done
DIST_URL=${DIST_URL%/}

STAGING=0
[ -n "$ROOT" ] && STAGING=1
R() { printf '%s%s' "$ROOT" "$1"; }

need_root() {
	if [ "$STAGING" = 0 ] && [ "$(id -u)" != 0 ]; then
		die "нужен root: sudo ./install.sh или curl -fsSL $DIST_SITE/install.sh | sudo bash"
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
# Дистрибутив — каталог с ./geo-watch, packaging/ и README.md; результат в $SRC.
# ---------------------------------------------------------------------------
# fetch URL FILE — скачать файл; нужен curl или wget.
fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 3 --connect-timeout 10 -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q --tries=3 --timeout=15 -O "$2" "$1"
	else
		die "для скачивания нужен curl или wget (apt install curl) — либо распакуйте скачанный вручную архив и запустите install.sh --local"
	fi
}

# download_dist — релиз $DIST_VERSION (без него — последний, он записан в VERSION на сайте)
# скачивается в $WORK и проверяется по контрольной сумме.
download_dist() {
	local arch ver name
	case "$(uname -m)" in
		x86_64) arch=amd64 ;;
		aarch64 | arm64) arch=arm64 ;;
		*) die "архитектура «$(uname -m)» не поддерживается: есть сборки amd64 и arm64" ;;
	esac
	ver=$DIST_VERSION
	if [ -z "$ver" ]; then
		fetch "$DIST_URL/VERSION" "$WORK/VERSION" || die "не удалось получить $DIST_URL/VERSION"
		ver=$(tr -d '[:space:]' <"$WORK/VERSION")
	fi
	[[ $ver =~ ^[A-Za-z0-9._-]+$ ]] || die "некорректная версия «$ver»"
	name="geo-watch_${ver}_linux_$arch"

	log "Скачиваю $DIST_URL/$name.tar.gz"
	fetch "$DIST_URL/$name.tar.gz" "$WORK/$name.tar.gz" \
		|| die "не удалось скачать $name.tar.gz — версии $ver для $arch нет на сайте?"
	fetch "$DIST_URL/geo-watch_${ver}_checksums.txt" "$WORK/checksums.txt" \
		|| die "не удалось скачать контрольные суммы для $ver"
	# Из файла с суммами обеих архитектур берём строку нашего архива.
	grep "  $name.tar.gz\$" "$WORK/checksums.txt" >"$WORK/want.txt" || die "в контрольных суммах нет $name.tar.gz"
	(cd "$WORK" && sha256sum -c --quiet want.txt) \
		|| die "контрольная сумма $name.tar.gz не сошлась — файл повреждён при скачивании, повторите установку"
	tar -xzf "$WORK/$name.tar.gz" -C "$WORK" || die "не удалось распаковать $name.tar.gz"
	SRC="$WORK/$name"
}

# local_dist — дистрибутив уже лежит рядом со скриптом: распакованный архив или сборка make build.
local_dist() {
	[ -x "$SRC_DIR/$BIN_NAME" ] && [ -f "$SRC_DIR/packaging/geo-watch.service" ] && [ -f "$SRC_DIR/README.md" ] \
		|| die "рядом с install.sh нужны ./$BIN_NAME, packaging/ и README.md — распакуйте архив дистрибутива или соберите его (make build)"
	SRC="$SRC_DIR"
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
	if [ "$LOCAL" = 1 ]; then local_dist; else download_dist; fi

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
	install -m 0755 "$SRC/$BIN_NAME" "$(R "$PREFIX/bin/$BIN_NAME")"
	install -m 0644 "$SRC/packaging/geo-watch.service" "$(R "$UNIT")"
	install -m 0644 "$SRC/README.md" "$(R "$PREFIX/share/doc/$SERVICE/README.md")"

	# Настройки: существующий файл обновляем только если явно задали параметры.
	CONF_TMP="$WORK/geo-watch.conf"
	if [ -e "$(R "$CONF")" ] && [ "$SET_EXPLICIT" = 0 ]; then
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
SRC=
CONF_TMP=
if [ "$LISTEN" != 127.0.0.1:8080 ] || [ -n "$AUTH$EXTRA_ARGS" ] || [ "$ENABLE_CT" = 1 ]; then
	SET_EXPLICIT=1
fi
case "$AUTH" in
	*\'*) die "в пароле нельзя использовать одинарную кавычку" ;;
	?*:*?) ;;
	?*) die "--auth должен быть в виде логин:пароль" ;;
esac
if [ "$LOCAL" = 1 ] && { [ -n "$DIST_VERSION" ] || [ "$DIST_URL" != "$DIST_SITE" ]; }; then
	die "--local не сочетается с --version и --url: версия задаётся каталогом, где лежит скрипт"
fi

WORK=$(mktemp -d) || die "mktemp"
trap 'rm -rf -- "$WORK"' EXIT

if [ "$UNINSTALL" = 1 ]; then
	uninstall
else
	install_service
fi
