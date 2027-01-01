#!/usr/bin/env bash
# Test only the --check branch. All artifacts and the HTTPS transport are fixtures.
set -euo pipefail
umask 077
cd "$(dirname "$0")"
bash -n install.sh
work="$(mktemp -d)"
cleanup() {
    rm -f -- "$work/installer" "$work/curl" "$work/log"
    for arch in amd64 arm64; do
        rm -f -- "$work/release test/zefir-hub-linux-$arch" "$work/release test/zefir-agent-linux-$arch"
    done
    rmdir -- "$work/release test" "$work"
}
trap cleanup EXIT
mkdir "$work/release test"
export FIXTURES="$work/release test"
for kind in hub agent; do
    for arch in amd64 arm64; do
        printf '%s-%s' "$kind" "$arch" > "$FIXTURES/zefir-$kind-linux-$arch"
    done
done
digest() { sha256sum "$FIXTURES/zefir-$1-linux-$2" | cut -c1-64; }
sed -e "s|@HUB_AMD64@|$(digest hub amd64)|g" -e "s|@HUB_ARM64@|$(digest hub arm64)|g" \
    -e "s|@AGENT_AMD64@|$(digest agent amd64)|g" -e "s|@AGENT_ARM64@|$(digest agent arm64)|g" \
    -e 's|@BASE_URL@|https://release.example.org/v1|g' install.sh > "$work/installer"
cat > "$work/curl" <<'MOCK'
#!/usr/bin/env bash
set -eu
[[ -z ${ZEFIR_BOT_TOKEN:-} && -z ${ZEFIR_GLOBALPING_TOKEN:-} ]]
[[ "$*" == *"--proto =https --proto-redir =https"* ]]
while [[ $1 != --output ]]; do shift; done
[[ $3 == "$WANT/"* ]]
printf '%s\n' "$3" >> "$FIXTURES/../log"
cp -- "$FIXTURES/${3##*/}" "$2"
MOCK
chmod +x "$work/curl"
export PATH="$work:$PATH" ZEFIR_BOT_TOKEN=dummy ZEFIR_GLOBALPING_TOKEN=dummy
bash "$work/installer" --check --from "file://$FIXTURES"
WANT=https://release.example.org/v1 bash "$work/installer" --check
WANT=https://install.example.org/files bash "$work/installer" --from 'https://install.example.org/files/' --check
WANT=https://github.com/project/hub/releases/latest/download bash "$work/installer" --check --repo project/hub
[[ $(wc -l < "$work/log") -eq 9 ]]
must_fail() {
    if bash "$work/installer" --check "$@" >/dev/null 2>&1; then
        printf 'Unexpected success: %s\n' "$*" >&2
        exit 1
    fi
}
must_fail --from http://install.example.org
must_fail --from https://install.example.org/files --repo project/hub
must_fail --repo ../foo
printf 'modified' >> "$FIXTURES/zefir-agent-linux-arm64"
must_fail --from "file://$FIXTURES"
printf 'install.sh checks passed\n'
