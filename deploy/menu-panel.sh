# Local update of an existing systemd installation. The original supervisor
# stays in place. Its service account owns the version selection and database.
update_panel() (
    local unit=zefir-hub.service assets=/opt/zefir-hub current stage item cmd
    local changed=0 prepared=0 committed=0 marker=0
    local -a files=(zefir-agent-linux-amd64 zefir-agent-linux-arm64 agent-version)
    for cmd in runuser flock curl sort; do
        command -v "$cmd" >/dev/null || die "Не найдена программа $cmd."
    done
    [[ $bundle_version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die 'Используйте установщик готового релиза.'
    [[ $(systemctl show -p User --value "$unit") == zefir-hub && $(id -u zefir-hub) != 0 ]] ||
        die 'Нужна служба zefir-hub с отдельной учётной записью.'
    systemctl is-active --quiet "$unit" || die 'Перед обновлением запустите службу zefir-hub.'
    for item in /opt "$assets"; do
        [[ -d $item && ! -L $item && $(stat -c %u "$item") == 0 ]] &&
            (( (8#$(stat -c %a "$item") & 0022) == 0 )) || die "Проверьте владельца и права $item."
    done
    exec 8<"$assets"
    flock -n 8 || die 'Другая установка уже работает.'
    panel_health() {
        local response pattern='"version"[[:space:]]*:[[:space:]]*"(v[0-9]+\.[0-9]+\.[0-9]+)"'
        response=$(curl -q -fs --noproxy '*' --max-time 2 --max-filesize 4096 http://127.0.0.1:8787/healthz) || return 1
        [[ $response =~ $pattern ]] || return 1
        printf '%s\n' "${BASH_REMATCH[1]}"
    }
    current=$(panel_health) || die 'Панель не отвечает на 127.0.0.1:8787/healthz.'
    if [[ $current == "$bundle_version" ]]; then
        printf 'Панель %s уже установлена.\n' "$current"
        return 0
    fi
    [[ $(printf '%s\n' "$bundle_version" "$current" | sort -V | tail -n 1) == "$bundle_version" ]] ||
        die "Текущая версия $current новее. Понижение версии отменено."
    confirm "Обновить панель с $current до $bundle_version? Панель ненадолго остановится." || return 0
    fetch_panel
    stage=$(mktemp -d "$assets/.update-XXXXXXXX") || die 'Не удалось подготовить каталог обновления.'
    selection() {
        ( cd / && runuser -u zefir-hub -- /usr/bin/env -i PATH=/usr/bin:/bin \
            "$stage/hub" stage-local "$@" </dev/null 3<&- 8<&- )
    }
    await_panel() {
        local i
        for ((i=0; i<40; i++)); do
            if [[ $(panel_health) == "$1" ]] && selection status "$1" 2>/dev/null; then
                return 0
            fi
            sleep 1
        done
        return 1
    }
    finish_update() {
        local result=$? failed=0
        trap - EXIT
        trap '' HUP INT TERM
        set +e
        if (( changed && !committed )); then
            printf 'Восстанавливаем панель %s…\n' "$current" >&2
            systemctl stop "$unit" || failed=1
            if (( prepared )); then selection restore "$current" || failed=1; fi
            for item in "${files[@]}"; do
                if [[ -f $stage/old-$item ]]; then
                    if [[ ! $stage/old-$item -ef $assets/$item ]]; then
                        mv -Tf -- "$stage/old-$item" "$assets/$item" || failed=1
                    fi
                elif [[ $item == agent-version && $marker == 0 ]]; then
                    rm -f -- "$assets/$item" || failed=1
                fi
            done
            systemctl start "$unit" && await_panel "$current" || failed=1
            if (( failed )); then
                printf 'Возврат не подтверждён. Сохранены файлы %s. Проверьте journalctl -u zefir-hub.\n' "$stage" >&2
                exit 1
            fi
            printf 'Прежняя версия %s снова отвечает.\n' "$current" >&2
            result=1
        fi
        for item in "${files[@]}"; do rm -f -- "$stage/$item" "$stage/old-$item"; done
        rm -f -- "$stage/hub"
        rmdir -- "$stage"
        exit "$result"
    }
    trap finish_update EXIT
    trap 'exit 1' HUP TERM INT
    install -o root -g root -m 0755 "$work/zefir-hub-linux-$host" "$stage/hub" || die 'Ошибка подготовки панели.'
    for item in "${files[@]}"; do
        if [[ $item == agent-version ]]; then
            printf '%s\n' "$bundle_version" > "$stage/$item" || die 'Ошибка подготовки версии агентов.'
            chmod 0644 "$stage/$item" || die 'Ошибка прав файла версии.'
            if [[ ! -e $assets/$item && ! -L $assets/$item ]]; then continue; fi
            marker=1
        else
            install -o root -g root -m 0644 "$work/$item" "$stage/$item" || die 'Ошибка подготовки агента.'
        fi
        [[ -f $assets/$item && ! -L $assets/$item && $(stat -c %u "$assets/$item") == 0 ]] ||
            die "Проверьте установку $assets/$item."
        ln -- "$assets/$item" "$stage/old-$item" || die 'Не удалось сохранить прежние установщики агентов.'
    done
    chmod 0755 "$stage" || die 'Ошибка прав каталога обновления.'
    selection status "$current" || die 'Не удалось проверить текущую версию. Панель не остановлена.'
    changed=1
    systemctl stop "$unit" || die 'Не удалось остановить панель.'
    prepared=1
    selection prepare "$current" || die 'Новая версия не подготовлена.'
    for item in "${files[@]}"; do
        mv -Tf -- "$stage/$item" "$assets/$item" || die 'Не удалось заменить установщик агента.'
    done
    systemctl start "$unit" && await_panel "$bundle_version" || die 'Новая версия не прошла проверку запуска.'
    committed=1
    printf 'Панель %s запущена. Установщики агентов для amd64 и arm64 обновлены.\n' "$bundle_version"
)
