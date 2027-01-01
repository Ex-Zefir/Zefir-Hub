#!/usr/bin/env bash
# Wait for the complete script before changing anything when read via curl.
{
set -euo pipefail
set +x
umask 077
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
Zefir Hub · Меню для Debian и Ubuntu с systemd
  bash install.sh                 Открыть меню в терминале
  bash install.sh --menu          Всегда показывать меню
  bash install.sh --panel         Первичная установка панели без выбора действия
  bash install.sh --check         Сверить файлы без установки и без root
  --repo OWNER/REPO               Скачать из GitHub Releases
  --from https://example.org/v1   Скачать из зеркала
  --from file:///absolute/release Использовать локальные файлы
Для автоматической установки панели задайте ZEFIR_URL, ZEFIR_OWNER и ZEFIR_BOT_TOKEN.
Дополнительно можно указать ZEFIR_BOT_NAME и ZEFIR_GLOBALPING_TOKEN.
HELP
}

ask() {
    local __reply
    printf '%s: ' "$2" >&3
    if [[ ${3:-} == secret ]]; then
        IFS= read -rs -u 3 __reply || die 'Ввод прерван.'
        printf '\n' >&3
    else
        IFS= read -r -u 3 __reply || die 'Ввод прерван.'
    fi
    printf -v "$1" '%s' "$__reply"
}
confirm() {
    local answer
    ask answer "$1 [д/Н]"
    case "$answer" in
        [yY]|[yY][eE][sS]|[дД]|[дД][аА]) return 0 ;;
        *) return 1 ;;
    esac
}
terminal() {
    { exec 3<>/dev/tty; } 2>/dev/null || die 'Нужен интерактивный терминал. При подключении по SSH используйте ssh -t. Для автоматической установки задайте ZEFIR_URL, ZEFIR_OWNER и ZEFIR_BOT_TOKEN.'
}
menu() {
    local color='' reset='' panel='не установлена' agent='не установлен'
    terminal
    if [[ -z ${NO_COLOR+x} && ${TERM:-dumb} != dumb ]]; then
        color=$'\033[1;36m'
        reset=$'\033[0m'
    fi
    if [[ -x /usr/local/bin/zefir-hub ]]; then panel='установлена'
    elif [[ -f /etc/zefir-hub/.menu-removed ]]; then panel='можно восстановить'; fi
    if [[ -x /usr/local/bin/zefir-agent ]]; then agent='установлен'
    elif [[ -f /etc/zefir-agent/.menu-removed ]]; then agent='можно восстановить'; fi
    printf '\n  %sZefir Hub%s  %s  ·  Linux %s\n' "$color" "$reset" "$bundle_version" "$host" >&3
    printf '  Панель — %s   ·   Агент — %s\n\n' "$panel" "$agent" >&3
    printf '  %s1%s  Установить панель\n  %s2%s  Установить агент на этот VPS\n' "$color" "$reset" "$color" "$reset" >&3
    printf '  %s3%s  Обновить панель\n  %s4%s  Обновить агент на этом VPS\n' "$color" "$reset" "$color" "$reset" >&3
    printf '  %s5%s  Удалить панель\n  %s6%s  Удалить агент с этого VPS\n\n' "$color" "$reset" "$color" "$reset" >&3
    printf '  %s0%s  Выход\n\n' "$color" "$reset" >&3
    while true; do
        ask action '  Выберите действие [0–6]'
        case "$action" in
            0) exit 0 ;;
            [1-6]) return 0 ;;
            *) printf '  Введите одну цифру от 0 до 6.\n' >&3 ;;
        esac
    done
}

mode=''
check=0
base=''
repo=''
while (( $# )); do
    case "$1" in
        --help|-h) usage; exit 0 ;;
        --menu|--panel|--check)
            [[ -z $mode ]] || die 'Выберите один режим запуска.'
            mode=$1
            if [[ $mode == --check ]]; then check=1; fi
            shift ;;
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
    x86_64|amd64) host=amd64; hub_hash=$hub_amd64; agent_hash=$agent_amd64 ;;
    aarch64|arm64) host=arm64; hub_hash=$hub_arm64; agent_hash=$agent_arm64 ;;
    *) die 'Поддерживаются только amd64 и arm64.' ;;
esac

action=''
if (( ! check )); then
    provisioned=0
    if [[ -n ${ZEFIR_URL:-} && -n ${ZEFIR_OWNER:-} && -n ${ZEFIR_BOT_TOKEN:-} ]]; then provisioned=1; fi
    if [[ $mode == --panel || ( -z $mode && $provisioned == 1 ) ]]; then
        action=1
        if (( ! provisioned )); then terminal; fi
    else
        menu
    fi
    [[ $EUID -eq 0 ]] || die 'Выполните команду от root или замените «| bash» на «| sudo bash».'
    PATH=/usr/sbin:/usr/bin:/sbin:/bin
    export PATH TMPDIR=/tmp
    [[ "$(uname -s)" == Linux && -d /run/systemd/system ]] || die 'Нужен Linux с systemd.'
    for cmd in systemctl install getent flock; do command -v "$cmd" >/dev/null || die "Не найдена команда $cmd."; done
    exec 7>/run/zefir-hub-installer.lock
    flock -n 7 || die 'Меню уже выполняет другую операцию.'
fi
command -v sha256sum >/dev/null || die 'Установите coreutils.'
if [[ $base == https://* || $action == 1 ]]; then command -v curl >/dev/null || die 'Установите curl и ca-certificates.'; fi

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
fetch_panel() {
    fetch "zefir-hub-linux-$host" "$hub_hash"
    fetch zefir-agent-linux-amd64 "$agent_amd64"
    fetch zefir-agent-linux-arm64 "$agent_arm64"
}
if (( check )); then
    fetch_panel
    printf 'SHA-256 проверены. Установка не выполнялась.\n'
    exit 0
fi

ZEFIR_REPO=${ZEFIR_REPO:-$repo}
# include: menu-agent.sh
# include: menu-panel.sh

trusted() {
    local mode
    [[ ! -L $1 && $(stat -c %u -- "$1") == 0 ]] || return 1
    mode=$(stat -c %a -- "$1") || return 1
    (( (8#$mode & 0022) == 0 ))
}
prompt() {
    [[ -z ${!1:-} ]] || return 0
    ask "$@"
}
panel_settings() {
    local key
    if (( ! provisioned )); then
        prompt ZEFIR_URL 'HTTPS-адрес панели, например https://hub.example.org'
        prompt ZEFIR_OWNER 'Числовой Telegram ID владельца'
        prompt ZEFIR_BOT_TOKEN 'Токен Telegram-бота' secret
        prompt ZEFIR_BOT_NAME 'Имя бота без @ (можно пропустить)'
        prompt ZEFIR_GLOBALPING_TOKEN 'Токен Globalping (можно пропустить)' secret
        prompt ZEFIR_REPO 'GitHub OWNER/REPO (можно пропустить)'
        prompt ZEFIR_PUBLIC_KEY 'Открытый ключ Ed25519 в base64 для обновлений (можно пропустить)'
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
}

install_panel() {
    local restore=0 path arch attempt marker=/etc/zefir-hub/.menu-removed ready=0
    for path in /usr/local /usr/local/bin /opt; do
        [[ -d $path ]] && trusted "$path" || die "Проверьте владельца и права $path."
    done
    for path in /usr/local/bin/zefir-hub /etc/systemd/system/zefir-hub.service /lib/systemd/system/zefir-hub.service /usr/lib/systemd/system/zefir-hub.service; do
        [[ ! -e $path && ! -L $path ]] || die "Объект $path уже существует. Для обновления панели выберите пункт 3."
    done
    if [[ -e /opt/zefir-hub || -L /opt/zefir-hub ]]; then
        [[ -f $marker && -d /opt/zefir-hub ]] && trusted /opt/zefir-hub || die 'Каталог /opt/zefir-hub уже занят.'
        for path in /opt/zefir-hub/{agent-version,zefir-agent-linux-amd64,zefir-agent-linux-arm64}; do
            [[ ! -e $path && ! -L $path ]] || die "Файл $path уже существует."
        done
    fi
    if [[ -f $marker ]]; then
        [[ $mode == --menu || ( $provisioned == 0 && $mode != --panel ) ]] || die 'Обнаружены сохранённые данные. Для восстановления запустите --menu.'
        for path in /etc/zefir-hub "$marker" /etc/zefir-hub/hub.env; do
            trusted "$path" || die "Проверьте владельца и права $path."
        done
        [[ -f /etc/zefir-hub/hub.env && -d /var/lib/zefir-hub && ! -L /var/lib/zefir-hub &&
           -f /var/lib/zefir-hub/hub.db && -f /var/lib/zefir-hub/versions.json &&
           $(id -u zefir-hub) != 0 && $(stat -c %U /var/lib/zefir-hub) == zefir-hub ]] || die 'Проверьте сохранённую базу, настройки и учётную запись панели.'
        confirm 'Восстановить службу с прежними настройками, базой и выбранной ранее версией панели?' || return 0
        restore=1
    else
        for path in /etc/zefir-hub /var/lib/zefir-hub; do
            [[ ! -e $path && ! -L $path ]] || die "Объект $path уже существует. Данные не перезаписаны."
        done
        if getent passwd zefir-hub >/dev/null || getent group zefir-hub >/dev/null; then
            die 'Учётная запись или группа zefir-hub уже существует. Установка остановлена.'
        fi
        command -v useradd >/dev/null || die 'Не найдена команда useradd.'
        panel_settings
    fi
    fetch_panel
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
    if (( ! restore )); then
        useradd --system --user-group --home-dir /var/lib/zefir-hub --no-create-home --shell /usr/sbin/nologin zefir-hub
        install -d -o zefir-hub -g zefir-hub -m 0700 /var/lib/zefir-hub
        install -d -o root -g root -m 0700 /etc/zefir-hub
        install -o root -g root -m 0600 "$work/hub.env" /etc/zefir-hub/hub.env
    fi
    install -d -o root -g root -m 0755 /opt/zefir-hub
    printf '%s\n' "$bundle_version" > /opt/zefir-hub/agent-version
    chmod 0644 /opt/zefir-hub/agent-version
    install -D -o root -g root -m 0755 "$work/zefir-hub-linux-$host" /usr/local/bin/zefir-hub
    for arch in amd64 arm64; do
        install -o root -g root -m 0644 "$work/zefir-agent-linux-$arch" "/opt/zefir-hub/zefir-agent-linux-$arch"
    done
    install -o root -g root -m 0644 "$work/zefir-hub.service" /etc/systemd/system/zefir-hub.service
    systemctl daemon-reload
    systemctl enable --now zefir-hub.service
    for ((attempt=0; attempt<30; attempt++)); do
        if systemctl is-active --quiet zefir-hub.service && curl -q -fs --max-time 2 --noproxy '*' http://127.0.0.1:8787/healthz | grep -Eq '"status"[[:space:]]*:[[:space:]]*"ok"'; then
            ready=1
            break
        fi
        sleep 1
    done
    (( ready )) || die 'Панель не ответила на 127.0.0.1:8787. Проверьте journalctl -u zefir-hub.'
    if (( restore )); then
        rm -- "$marker"
        printf 'Служба панели восстановлена. Настройки и база сохранены. Для обновления используйте пункт 3.\n'
    else
        printf 'Zefir Hub запущен. Для %s направьте существующий Nginx на http://127.0.0.1:8787. Настройки Nginx не менялись.\n' "$ZEFIR_URL"
        printf 'Откройте /start в личном чате бота.\n'
    fi
}

remove_service() {
    local name=$1 units=/etc/systemd/system bin="/usr/local/bin/$1" marker="/etc/$1/.menu-removed"
    local cfg start answer path role socket helper version reinstall
    local -a stop=("$name.service") files=("$units/$name.service" "$bin")
    if [[ $name == zefir-hub ]]; then
        cfg=/etc/zefir-hub/hub.env
        start="$bin supervise"
        reinstall=1
    else
        cfg=/etc/zefir-agent/config.json
        start="$bin --config $cfg"
        reinstall=2
    fi
    [[ -f $bin && -x $bin && -f $units/$name.service && -f $cfg && -d /var/lib/$name && ! -L /var/lib/$name ]] ||
        die "Не найдена стандартная установка $name."
    for path in /usr/local /usr/local/bin "/etc/$name" "$cfg" "$bin" "$units/$name.service"; do
        trusted "$path" || die "Проверьте владельца и права $path."
    done
    [[ ! -e $marker && ! -L $marker ]] || die 'Обнаружена отметка предыдущего удаления. Проверьте состояние службы.'
    grep -Fxq "ExecStart=$start" "$units/$name.service" && grep -Fxq "User=$name" "$units/$name.service" ||
        die 'Служба отличается от стандартной. Удаление отменено.'
    if [[ $name == zefir-hub ]]; then
        trusted /opt && trusted /opt/zefir-hub || die 'Проверьте права /opt/zefir-hub.'
        for path in /opt/zefir-hub/{agent-version,zefir-agent-linux-amd64,zefir-agent-linux-arm64}; do
            if [[ -e $path || -L $path ]]; then
                [[ -f $path ]] && trusted "$path" || die "Неизвестный объект $path."
                files+=("$path")
            fi
        done
        version=$(timeout 5 runuser -u "$name" -- "$bin" --version 3>&-)
        version=${version#Zefir Hub }
    else
        exec 9</etc/zefir-agent
        flock -n 9 || die 'Уже выполняется установка или обновление агента.'
        for role in observer reboot control; do
            socket="$name-$role.socket"
            helper="$name-$role@.service"
            if [[ ! -e $units/$socket && ! -L $units/$socket && ! -e $units/$helper && ! -L $units/$helper ]]; then continue; fi
            [[ -f $units/$socket && -f $units/$helper ]] && trusted "$units/$socket" && trusted "$units/$helper" &&
                grep -Fxq "ListenStream=/run/$name-$role.sock" "$units/$socket" &&
                grep -Fxq "ExecStart=$bin --local-$role" "$units/$helper" || die "Проверьте службу $helper и сокет."
            stop+=("$socket")
            files+=("$units/$socket" "$units/$helper")
        done
        version=$(timeout 5 runuser -u "$name" -- "$bin" --version 3>&- 9>&-)
    fi
    [[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die 'Не удалось определить версию программы.'
    printf 'Служба %s будет остановлена и удалена вместе с установленной программой.\n' "$name"
    printf 'Сохранятся /etc/%s, /var/lib/%s и системная учётная запись. В настройках останутся секреты.\n' "$name" "$name"
    ask answer "Для подтверждения введите $name"
    if [[ $answer != "$name" ]]; then printf 'Удаление отменено.\n'; return 0; fi
    systemctl disable --now "${stop[@]}"
    printf '%s\n' "$version" > "$marker"
    rm -- "${files[@]}"
    if [[ $name == zefir-hub ]]; then rmdir --ignore-fail-on-non-empty /opt/zefir-hub; fi
    systemctl daemon-reload
    printf 'Служба %s удалена. Для восстановления выберите пункт %s.\n' "$name" "$reinstall"
}

case "$action" in
    1) install_panel ;;
    2) install_agent ;;
    3) update_panel ;;
    4) update_agent ;;
    5) remove_service zefir-hub ;;
    6) remove_service zefir-agent ;;
esac
}
