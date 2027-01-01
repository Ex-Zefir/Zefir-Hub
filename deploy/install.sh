#!/usr/bin/env bash
# Zefir Hub, initial installation on Debian/Ubuntu. The build inserts the
# release URL and the SHA-256 of each artifact. Do not pipe an untrusted
# script into a privileged shell.
set -euo pipefail
set +x
umask 077
# Keep any environment-provided secrets out of child processes.
export -n ZEFIR_BOT_TOKEN ZEFIR_GLOBALPING_TOKEN

default_base='@BASE_URL@'
bundle_version='dev'
hub_amd64='@HUB_AMD64@'
hub_arm64='@HUB_ARM64@'
agent_amd64='@AGENT_AMD64@'
agent_arm64='@AGENT_ARM64@'

die() { printf 'Ошибка: %s\n' "$*" >&2; exit 1; }
usage() {
    cat <<'HELP'
Zefir Hub · первоначальная установка на Debian и Ubuntu
  bash install.sh --from https://example.org/release
  bash install.sh --repo OWNER/REPO
  bash install.sh --from file:///absolute/release --check
  --check  Только проверить файлы. Установка и права root не нужны.
Настройки: ZEFIR_URL, ZEFIR_OWNER, ZEFIR_BOT_TOKEN.
Дополнительно: ZEFIR_BOT_NAME, ZEFIR_GLOBALPING_TOKEN, ZEFIR_REPO, ZEFIR_PUBLIC_KEY.
HELP
}

check=0
base=''
repo=''
while (( $# )); do
    case "$1" in
        --help|-h) usage; exit 0 ;;
        --check) check=1; shift ;;
        --from|--repo)
            [[ $# -ge 2 && -n "$2" && -z "$base" && -z "$repo" ]] || die 'Задайте один источник, --from или --repo.'
            if [[ "$1" == --repo ]]; then repo=$2; else base=$2; fi
            shift 2 ;;
        *) usage >&2; die 'Неизвестный параметр.' ;;
    esac
done
repo_re='^[A-Za-z0-9_-]+/[A-Za-z0-9_-][A-Za-z0-9._-]*$'
if [[ -n $repo ]]; then
    [[ $repo =~ $repo_re ]] || die 'Репозиторий задаётся как OWNER/REPO.'
    base="https://github.com/$repo/releases/latest/download"
elif [[ -z $base ]]; then
    base=$default_base
fi
base=${base%/}
case "$base" in
    https://*) [[ $base =~ ^https://[a-zA-Z0-9.-]+(:[0-9]+)?(/[a-zA-Z0-9._/~%+-]*)?$ ]] || die 'Некорректный HTTPS-адрес релиза.' ;;
    file:///*) [[ -d ${base#file://} ]] || die 'Папка локального релиза не найдена.' ;;
    *) die 'Укажите --from https://host/releases, --from file:///полный/путь или --repo OWNER/REPO.' ;;
esac
case "$(uname -m)" in
    x86_64|amd64) host=amd64; hub_hash=$hub_amd64 ;;
    aarch64|arm64) host=arm64; hub_hash=$hub_arm64 ;;
    *) die 'Поддерживаются только amd64 и arm64.' ;;
esac

if (( ! check )); then
    [[ $EUID -eq 0 ]] || die 'Для установки запустите скрипт от root.'
    [[ "$(uname -s)" == Linux && -d /run/systemd/system ]] || die 'Нужен Linux с systemd.'
    PATH=/usr/sbin:/usr/bin:/sbin:/bin
    export PATH
    for cmd in useradd systemctl install getent; do command -v "$cmd" >/dev/null || die "Не найдена команда $cmd."; done
    for path in /usr/local/bin/zefir-hub /etc/zefir-hub /opt/zefir-hub /var/lib/zefir-hub /etc/systemd/system/zefir-hub.service /lib/systemd/system/zefir-hub.service /usr/lib/systemd/system/zefir-hub.service; do
        [[ ! -e $path && ! -L $path ]] || die "Объект $path уже существует. Первичная установка отменена, для обновления воспользуйтесь панелью."
    done
    if getent passwd zefir-hub >/dev/null || getent group zefir-hub >/dev/null; then
        die 'Учётная запись или группа zefir-hub уже существует. Установка остановлена.'
    fi
    export TMPDIR=/tmp
fi
command -v sha256sum >/dev/null || die 'Установите coreutils.'
if [[ $base == https://* ]]; then command -v curl >/dev/null || die 'Установите curl и ca-certificates.'; fi

work="$(mktemp -d)"
cleanup() {
    rm -f -- "$work/zefir-hub-linux-$host" "$work/zefir-agent-linux-amd64" "$work/zefir-agent-linux-arm64" "$work/hub.env" "$work/zefir-hub.service"
    rmdir -- "$work"
}
trap cleanup EXIT
fetch() {
    local name=$1 hash=$2 file="$work/$1"
    [[ $hash =~ ^[0-9a-fA-F]{64}$ ]] || die "Для $name не задана SHA-256. Используйте install.sh из готового релиза."
    if [[ $base == https://* ]]; then
        curl --disable --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
            --connect-timeout 15 --max-time 300 --retry 2 --output "$file" "$base/$name"
    else
        local src="${base#file://}/$name"
        [[ -f $src ]] || die "Не найден $name."
        cp -- "$src" "$file"
    fi
    [[ -s $file ]] || die "Пустой файл $name."
    ( cd "$work" && printf '%s  %s\n' "$hash" "$name" | sha256sum -c - ) || die "Не совпала контрольная сумма $name."
}
fetch "zefir-hub-linux-$host" "$hub_hash"
fetch zefir-agent-linux-amd64 "$agent_amd64"
fetch zefir-agent-linux-arm64 "$agent_arm64"
if (( check )); then
    printf 'SHA-256 проверены. Установка не выполнялась.\n'
    exit 0
fi

# Read from the controlling terminal even if the script itself came in on stdin.
ZEFIR_REPO=${ZEFIR_REPO:-$repo}
if [[ -z ${ZEFIR_URL:-} || -z ${ZEFIR_OWNER:-} || -z ${ZEFIR_BOT_TOKEN:-} ]]; then
    exec 3<>/dev/tty || die 'Для установки без терминала задайте ZEFIR_URL, ZEFIR_OWNER и ZEFIR_BOT_TOKEN.'
    prompt() {
        local key=$1 label=$2 value
        [[ -z ${!key:-} ]] || return 0
        printf '%s: ' "$label" >&3
        if [[ ${3:-} == secret ]]; then
            IFS= read -r -s -u 3 value
            printf '\n' >&3
        else
            IFS= read -r -u 3 value
        fi
        printf -v "$key" '%s' "$value"
    }
    prompt ZEFIR_URL 'HTTPS-адрес панели, например https://hub.example.org'
    prompt ZEFIR_OWNER 'Числовой Telegram ID владельца'
    prompt ZEFIR_BOT_TOKEN 'Токен Telegram-бота' secret
    prompt ZEFIR_BOT_NAME 'Имя бота без @ (можно пропустить)'
    prompt ZEFIR_GLOBALPING_TOKEN 'Токен Globalping (можно пропустить)' secret
    prompt ZEFIR_REPO 'GitHub OWNER/REPO (можно пропустить)'
    prompt ZEFIR_PUBLIC_KEY 'Открытый ключ Ed25519 в base64 для обновлений (можно пропустить)'
    exec 3>&-
fi
ZEFIR_URL=${ZEFIR_URL%/}
[[ $ZEFIR_URL =~ ^https://[A-Za-z0-9.-]+(:[0-9]{1,5})?$ ]] || die 'Некорректный адрес панели.'
[[ $ZEFIR_OWNER =~ ^[1-9][0-9]{0,15}$ ]] || die 'Некорректный ID владельца.'
[[ $ZEFIR_BOT_TOKEN =~ ^[0-9]+:[a-zA-Z0-9_-]+$ ]] || die 'Некорректный формат токена Telegram.'
[[ ${ZEFIR_BOT_NAME:-} =~ ^[a-zA-Z0-9_]*$ ]] || die 'Укажите имя бота без @.'
[[ ${ZEFIR_GLOBALPING_TOKEN:-} =~ ^[A-Za-z0-9._~+/=-]*$ ]] || die 'Некорректный формат токена Globalping.'
[[ -z $ZEFIR_REPO || $ZEFIR_REPO =~ $repo_re ]] || die 'Некорректное имя репозитория.'
[[ -z ${ZEFIR_PUBLIC_KEY:-} || $ZEFIR_PUBLIC_KEY =~ ^[a-zA-Z0-9+/]{43}=$ ]] || die 'Некорректный формат публичного ключа.'
for key in ZEFIR_URL ZEFIR_OWNER ZEFIR_BOT_TOKEN ZEFIR_BOT_NAME ZEFIR_GLOBALPING_TOKEN ZEFIR_REPO ZEFIR_PUBLIC_KEY; do
    printf '%s=%s\n' "$key" "${!key:-}"
done > "$work/hub.env"
unset ZEFIR_BOT_TOKEN ZEFIR_GLOBALPING_TOKEN
cat > "$work/zefir-hub.service" <<'UNIT'
[Unit]
Description=Zefir Hub
Wants=network-online.target
After=network-online.target

[Service]
Type=exec
User=zefir-hub
Group=zefir-hub
WorkingDirectory=/var/lib/zefir-hub
EnvironmentFile=/etc/zefir-hub/hub.env
ExecStart=/usr/local/bin/zefir-hub supervise
Restart=on-failure
RestartSec=5
UMask=0077
NoNewPrivileges=yes
CapabilityBoundingSet=
PrivateTmp=yes
PrivateDevices=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=/var/lib/zefir-hub
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
RestrictSUIDSGID=yes

[Install]
WantedBy=multi-user.target
UNIT

useradd --system --user-group --home-dir /var/lib/zefir-hub --no-create-home --shell /usr/sbin/nologin zefir-hub
install -d -o zefir-hub -g zefir-hub -m 0700 /var/lib/zefir-hub
install -d -o root -g root -m 0700 /etc/zefir-hub
install -d -o root -g root -m 0755 /opt/zefir-hub
printf '%s\n' "$bundle_version" > /opt/zefir-hub/agent-version
chmod 0644 /opt/zefir-hub/agent-version
install -o root -g root -m 0600 "$work/hub.env" /etc/zefir-hub/hub.env
install -D -o root -g root -m 0755 "$work/zefir-hub-linux-$host" /usr/local/bin/zefir-hub
for arch in amd64 arm64; do
    install -o root -g root -m 0644 "$work/zefir-agent-linux-$arch" "/opt/zefir-hub/zefir-agent-linux-$arch"
done
install -o root -g root -m 0644 "$work/zefir-hub.service" /etc/systemd/system/zefir-hub.service
systemctl daemon-reload
systemctl enable --now zefir-hub.service
systemctl is-active --quiet zefir-hub.service || die 'Проверьте журнал командой journalctl -u zefir-hub.'
printf 'Zefir Hub запущен. Для %s направьте существующий Nginx на http://127.0.0.1:8787. Настройки Nginx не менялись.\n' "$ZEFIR_URL"
printf 'Проверьте состояние службы через systemctl status zefir-hub и откройте /start в личном чате бота.\n'
