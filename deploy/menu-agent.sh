# Included in the release installer. Keep credentials off the command line.
install_agent() (
    set +x
    local agent_url=${ZEFIR_URL:-} agent_code='' cfg=/etc/zefir-agent/config.json
    local -a options=()
    export -n agent_code
    if [[ -f $cfg && ! -e /usr/local/bin/zefir-agent && -f /etc/zefir-agent/.menu-removed ]]; then
        if confirm 'Восстановить службу с сохранённой регистрацией и прежним разрешением на перезагрузку?'; then
            agent_replace restore
        fi
        return 0
    fi
    local item
    for item in "$cfg" /etc/zefir-agent/.menu-removed /usr/local/bin/zefir-agent /etc/systemd/system/zefir-agent.service; do
        [[ ! -e $item && ! -L $item ]] || die 'Обнаружена предыдущая установка. Для действующего агента выберите пункт 4.'
    done
    [[ -n $agent_url ]] || ask agent_url 'HTTPS-адрес панели, например https://hub.example.org'
    agent_url=${agent_url%/}
    [[ $agent_url =~ ^https://[a-zA-Z0-9.-]+(:[0-9]{1,5})?(/[a-zA-Z0-9._~%+/-]*)?$ ]] || die 'Нужен HTTPS-адрес панели без логина, пароля и параметров.'
    fetch "zefir-agent-linux-$host" "$agent_hash"
    # /tmp may be mounted noexec. Only run the SHA-checked image from a
    # private directory on the same filesystem as the installed program.
    trusted /usr/local || die 'Проверьте права /usr/local.'
    if [[ ! -e /usr/local/bin && ! -L /usr/local/bin ]]; then
        install -d -o root -g root -m 0755 /usr/local/bin
    fi
    trusted /usr/local/bin || die 'Проверьте права /usr/local/bin.'
    local stage image
    stage=$(mktemp -d /usr/local/bin/.zefir-install.XXXXXXXX)
    image="$stage/agent"
    trap 'rm -f -- "$image"; rmdir -- "$stage"' EXIT
    install -o root -g root -m 0700 "$work/zefir-agent-linux-$host" "$image"
    [[ $("$image" --version) == "$bundle_version" ]] || die 'Версия файла агента не соответствует выпуску.'
    if confirm 'Разрешить уполномоченным администраторам панели перезагружать этот VPS? По умолчанию нет.'; then
        options+=(--allow-reboot)
    fi
    ask agent_code 'Одноразовый код из панели' secret
    [[ -n $agent_code && $agent_code != *[[:space:]]* && ${#agent_code} -le 1024 ]] || die 'Неверный формат одноразового кода.'
    printf '%s\n' "$agent_code" | "$image" --install --panel "$agent_url" --code-stdin "${options[@]}"
    unset agent_code
    printf 'Агент %s установлен. Проверьте появление метрик VPS в панели.\n' "$bundle_version"
)

# updates.json belongs to the service account. Never execute a worker or
# import code from its writable directory as root. The only stdout is a tag.
agent_state() {
    timeout 12 runuser -u zefir-agent -- "$dir/helper" --menu-state "$@" 3>&- 9>&-
}

update_agent() { agent_replace update; }

agent_replace() (
    local mode=$1 bin=/usr/local/bin/zefir-agent cfg=/etc/zefir-agent/config.json
    local marker=/etc/zefir-agent/.menu-removed unit=zefir-agent.service units=/etc/systemd/system
    local previous current dir nonce cmd item pid enabled=0 changed=0 done_ok=0
    local -a sockets=(zefir-agent-observer.socket)
    local -a files=(zefir-agent.service zefir-agent-observer.socket zefir-agent-observer@.service zefir-agent-reboot.socket zefir-agent-reboot@.service zefir-agent-control.socket zefir-agent-control@.service)
    for cmd in runuser timeout flock; do
        command -v "$cmd" >/dev/null || die "Для работы с агентом требуется $cmd."
    done
    [[ -f $cfg && -d /var/lib/zefir-agent ]] || die 'Локальный агент не найден. Выберите пункт 2.'
    for item in /usr/local /usr/local/bin /etc/zefir-agent "$cfg"; do
        trusted "$item" || die "Проверьте владельца и права $item."
    done
    exec 9</etc/zefir-agent
    flock -n 9 || die 'Уже выполняется установка или обновление агента.'
    if [[ $mode == restore ]]; then
        [[ ! -e $bin && ! -L $bin && -f $marker ]] && trusted "$marker" || die 'Восстановление не подтверждено отметкой удаления.'
        previous=$(cat -- "$marker")
        for item in "${files[@]}"; do
            [[ ! -e $units/$item && ! -L $units/$item ]] || die "Уже существует $units/$item."
        done
    else
        [[ -f $bin && -x $bin && -f $units/$unit ]] && trusted "$bin" && trusted "$units/$unit" || die 'Установленная служба агента не найдена или имеет небезопасные права.'
        [[ $(systemctl show -p User --value "$unit") == zefir-agent ]] || die 'Проверьте пользователя службы агента.'
        previous=$(timeout 5 runuser -u zefir-agent -- "$bin" --version 3>&- 9>&-)
        if systemctl is-active --quiet "$unit"; then enabled=1; fi
    fi
    fetch "zefir-agent-linux-$host" "$agent_hash"
    dir=$(mktemp -d /usr/local/bin/.zefir-menu.XXXXXXXX)
    nonce=${dir##*.}
    agent_finish() {
        local status=$? failed=0
        trap - EXIT HUP TERM INT
        set +e
        if (( changed && ! done_ok )); then
            printf 'Восстанавливаем предыдущее состояние агента.\n' >&2
            timeout 30 systemctl stop "$unit" >/dev/null 2>&1 || :
            if [[ $mode == restore ]]; then
                systemctl disable --now "$unit" "${sockets[@]}" >/dev/null 2>&1 || :
                for item in "${files[@]}"; do rm -f -- "$units/$item" || failed=1; done
                rm -f -- "$bin" || failed=1
                systemctl daemon-reload || failed=1
            elif [[ ! $dir/old -ef $bin ]]; then
                mv -Tf -- "$dir/old" "$bin" || failed=1
            fi
            agent_state restore "$previous" "$nonce" || failed=1
            if (( enabled )); then timeout 30 systemctl start "$unit" || failed=1; fi
        fi
        if (( failed )); then
            printf 'Откат не подтверждён. Проверьте службу и резервные файлы в %s.\n' "$dir" >&2
            exit 1
        fi
        rm -f -- "$dir/old" "$dir/new" "$dir/helper"
        rmdir -- "$dir"
        exit "$status"
    }
    trap agent_finish EXIT
    trap 'exit 1' HUP TERM INT
    install -o root -g root -m 0755 "$work/zefir-agent-linux-$host" "$dir/new"
    [[ $("$dir/new" --version) == "$bundle_version" ]] || die 'Версия агентского файла не совпадает с выпуском.'
    chgrp zefir-agent "$dir"
    chmod 0710 "$dir"
    ln -- "$dir/new" "$dir/helper"
    if [[ $mode == restore ]]; then agent_state recover "$previous"; fi
    current=$(agent_state inspect "$previous") || die 'Не удалось определить рабочую версию. Дождитесь завершения обновления через панель.'
    [[ $bundle_version =~ ^v[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$ && $current =~ ^v[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$ ]] || die 'Нужен выпуск с версией vX.Y.Z.'
    if [[ $mode == update && $current == "$bundle_version" && $previous == "$bundle_version" ]]; then
        printf 'Агент %s уже установлен.\n' "$current"
        return 0
    fi
    [[ $(printf '%s\n' "$bundle_version" "$current" | sort -V | tail -n 1) == "$bundle_version" ]] || die "Рабочая версия $current новее $bundle_version. Откат отменён."
    if [[ $mode == update ]] && ! confirm "Обновить агент с $current до $bundle_version? Сбор метрик ненадолго прервётся."; then
        return 0
    fi
    if [[ $mode == update ]]; then
        ln -- "$bin" "$dir/old"
        chmod --reference="$bin" "$dir/new"
        chown --reference="$bin" "$dir/new"
    fi
    changed=1
    if [[ $mode == update ]]; then timeout 30 systemctl stop "$unit"; fi
    agent_state prepare "$previous" "$nonce" "$current" || die 'Состояние агента изменилось. Повторите после свежего отчёта.'
    mv -Tf -- "$dir/new" "$bin"
    if [[ $mode == restore ]]; then
        "$bin" --restore-units
        if [[ -f $units/zefir-agent-reboot.socket ]]; then sockets+=(zefir-agent-reboot.socket); fi
        if [[ -f $units/zefir-agent-control.socket ]]; then sockets+=(zefir-agent-control.socket); fi
        systemctl daemon-reload
        systemctl enable --now "${sockets[@]}"
        systemctl enable "$unit"
    fi
    timeout 30 systemctl start "$unit"
    pid=$(systemctl show -p MainPID --value "$unit")
    sleep 5
    [[ $pid =~ ^[1-9][0-9]*$ && $pid == "$(systemctl show -p MainPID --value "$unit")" ]] && systemctl is-active --quiet "$unit" || die 'Новая служба не прошла проверку запуска.'
    if [[ $mode == update && $enabled == 0 ]]; then timeout 30 systemctl stop "$unit"; fi
    if [[ $mode == restore ]]; then rm -- "$marker"; fi
    done_ok=1
    agent_state finish "$previous" "$nonce" || printf 'Не удалось удалить резервные файлы состояния агента.\n' >&2
    printf 'Агент %s установлен, регистрация и разрешения сохранены.\n' "$bundle_version"
)
