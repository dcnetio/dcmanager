#!/bin/bash
set -e -o pipefail
scripts_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT
export test_root="$test_dir/host" test_calls="$test_dir/commands"
mkdir -p "$test_root/etc/bash_completion.d" "$test_root/etc/systemd/system" "$test_root/usr/bin" "$test_root/usr/local/bin" "$test_dir/package/scripts" "$test_dir/package/bin" "$test_dir/package/etc"
printf '%s\n' 'ID=ubuntu' 'VERSION_CODENAME=jammy' > "$test_root/etc/os-release"
printf '%s\n' 'new-binary' > "$test_dir/package/bin/dc"
cp "$scripts_dir/../etc/"* "$test_dir/package/etc/"
cp "$scripts_dir/uninstall.sh" "$test_dir/package/scripts/"
# Redirect every absolute host path used by the entry point into the fixture.
sed -e "s|/opt/dcnetio|$test_root/opt/dcnetio|g" \
    -e "s|/usr/local/bin|$test_root/usr/local/bin|g" \
    -e "s|/usr/bin/dc|$test_root/usr/bin/dc|g" \
    -e "s|/etc/|$test_root/etc/|g" \
    -e "s|\$localbasedir$test_root/etc/|\$localbasedir/etc/|g" \
    "$scripts_dir/../install.sh" > "$test_dir/package/install.sh"
cat > "$test_dir/package/scripts/init.sh" <<'MOCKS'
GREEN='' RED='' NC=''
id() { if [[ "$1" == -u ]]; then echo 0; elif [[ "$1" == -un ]]; then echo tester; else return 0; fi; }
uname() { if [[ "$1" == -m ]]; then echo x86_64; else command uname "$@"; fi; }
date() { if [[ "$1" == --date=* ]]; then echo 100; else command date "$@"; fi; }
getent() { echo fixture; }
usermod() { :; }
chown() { :; }
sudo() { "$@"; }
sed() {
    if [[ "$1" == -i && "$(uname -s)" != Linux ]]; then
        shift
        command sed -i '' "$@"
    else
        command sed "$@"
    fi
}
flock() { :; }
systemctl() {
    printf 'systemctl %s\n' "$*" >> "$test_calls"
    if [[ "$1" == is-active && "$*" != *dc.service ]]; then return 0; fi
    return 0
}
prepare_install_sources() { printf '%s\n' fixture > "$4"; }
install_base_depenencies() { echo dependencies >> "$test_calls"; }
install_sgx_env() { echo sgx >> "$test_calls"; }
install_docker() { echo docker >> "$test_calls"; }
pull_existing_images() { echo preserve >> "$test_calls"; [[ "${fail_pull:-false}" != true ]]; }
install_docker_images() { echo international >> "$test_calls"; }
install_docker_images_cn() { echo domestic >> "$test_calls"; }
MOCKS
# Run the standalone maintenance script only against redirected fixture paths.
repair="$test_dir/package/scripts/repair-badger-dir.sh"
sed -e "s|/run/dcnetio|$test_root/run/dcnetio|g" \
    -e "s|/etc/tmpfiles.d|$test_root/fixture/tmpfiles.d|g" \
    "$scripts_dir/repair-badger-dir.sh" > "$repair"
cat > "$repair.fixture" <<'FIXTURE'
    id() { echo 0; }
    getent() { return 0; }
    install() { mkdir -p "${!#}"; }
    stat() { [[ -d "$3" ]] && echo '2710 root:dcnetio'; }
    systemd-tmpfiles() { grep -Fxq "d $test_root/run/dcnetio 2710 root dcnetio -" "$2"; }
FIXTURE
cat "$repair" >> "$repair.fixture"
mv "$repair.fixture" "$repair"
: > "$test_calls"
bash "$test_dir/package/install.sh" --registry cn > "$test_dir/output"
grep -Fxq domestic "$test_calls"
grep -q '^registry: cn$' "$test_root/opt/dcnetio/etc/manage_config.yaml"
[[ -L "$test_root/usr/local/bin/dc" ]]
printf '%s\n' 'nodeImage: pinned:v9' 'registry: cn' > "$test_root/opt/dcnetio/etc/manage_config.yaml"
: > "$test_calls"
bash "$test_dir/package/install.sh" --registry en > "$test_dir/output"
grep -Fxq preserve "$test_calls"
grep -Fxq 'nodeImage: pinned:v9' "$test_root/opt/dcnetio/etc/manage_config.yaml"
grep -Fxq 'registry: cn' "$test_root/opt/dcnetio/etc/manage_config.yaml"
[[ $(head -n 1 "$test_calls") == dependencies ]]
[[ $(sed -n '3p' "$test_calls") == 'systemctl stop dc.service' ]]
grep -Fxq 'systemctl restart dc.service' "$test_calls"
: > "$test_calls"
fail_pull=true bash "$test_dir/package/install.sh" --registry cn > "$test_dir/output" 2> "$test_dir/error" && exit 1
! grep -q 'systemctl restart' "$test_calls"
grep -q 'Installation failed' "$test_dir/error"
bash "$test_dir/package/install.sh" --registry en --overwrite-config > "$test_dir/output"
grep -Fxq international "$test_calls"
grep -Fxq 'registry: en' "$test_root/opt/dcnetio/etc/manage_config.yaml"
backup_found=false
for snapshot in "$test_root/opt/dcnetio/"config-backup.*; do
    if grep -q '^nodeImage: pinned:v9$' "$snapshot/manage_config.yaml" 2>/dev/null; then backup_found=true; fi
done
[[ "$backup_found" == true ]]
rm "$test_root/usr/local/bin/dc"
printf '%s\n' unrelated > "$test_root/usr/bin/dc"
bash "$test_dir/package/install.sh" > "$test_dir/output" 2> "$test_dir/error"
[[ $(cat "$test_root/usr/bin/dc") == unrelated ]]
[[ -L "$test_root/usr/local/bin/dc" ]]
printf '%s\n' 'Installer entry checks passed (redirected fixture and mock commands only).'

# Check both boot paths, including upgrades that preserve the existing YAML.
unit="$test_root/etc/systemd/system/dc.service"
grep -Fxq 'User=dcnetio' "$unit"
grep -F 'ExecStartPre=-+' "$unit" | grep -F 'd /run/dcnetio 2710 root dcnetio -' | grep -Fq 'systemd-tmpfiles --create -'

(
    dir="$test_root/run/dcnetio"
    rule="$test_root/fixture/tmpfiles.d/dcnetio-badger.conf"
    bash "$repair" --check
    rmdir "$dir"
    rm "$rule"
    bash "$repair" --check && exit 1
    [[ ! -e "$dir" && ! -e "$rule" ]]
    bash "$repair"
    bash "$repair" --check
    rmdir "$dir"
    bash "$repair" --check && exit 1
    bash "$repair"
    bash "$repair" --check
    rmdir "$dir"
    echo custom > "$rule"
    : > "$test_calls"
    bash "$test_dir/package/install.sh" > "$test_dir/output" 2> "$test_dir/error" && exit 1
    if grep -Fq 'systemctl stop dc.service' "$test_calls"; then exit 1; fi
    bash "$repair" --check && exit 1
    bash "$repair" && exit 1
    [[ $(cat "$rule") == custom ]]
    [[ ! -e "$dir" ]]
    rm "$rule"
    ln -s "$test_root" "$dir"
    bash "$repair" && exit 1
    [[ -L "$dir" ]]
)
echo 'Badger directory checks passed.'

# Ubuntu CI exercises real tmpfiles parsing and setgid inheritance without
# touching /run or changing any host accounts.
if [[ $(uname -s) == Linux && -x /usr/bin/systemd-tmpfiles ]]; then
    socket_dir="$test_dir/socket-dir"
    printf 'd %s 2710 %s %s -\n' "$socket_dir" "$(id -u)" "$(id -g)" |
        /usr/bin/systemd-tmpfiles --create -
    [[ $(stat -c '%a %u:%g' "$socket_dir") == "2710 $(id -u):$(id -g)" ]]
    python3 - "$socket_dir" <<'SOCKET'
import os, socket, sys
path = os.path.join(sys.argv[1], 'badger-service.sock')
with socket.socket(socket.AF_UNIX) as server:
    server.bind(path)
    assert os.stat(path).st_gid == os.stat(sys.argv[1]).st_gid
SOCKET
fi
