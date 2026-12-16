#!/bin/bash
set -e -o pipefail

scripts_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
bash -n "$scripts_dir/init.sh"
bash -n "$scripts_dir/uninstall.sh"
source "$scripts_dir/init.sh"
source <(awk '/^set -e -o pipefail$/ {exit} {print}' "$scripts_dir/uninstall.sh")

test_dir=$(mktemp -d)
trap 'rm -rf "$test_dir"' EXIT
config_file="$test_dir/manage_config.yaml"
command_log="$test_dir/commands"
pull_failure=0
docker() {
    [[ "$#" == 2 && "$1" == pull ]] || return 99
    printf '%s\n' "$2" >> "$command_log"
    return "$pull_failure"
}

check_image() {
    local expected_result="$1" expected_image="$2" before result
    printf '%s' "$3" > "$config_file"
    if [[ "$3" != *badgerServiceMode* ]]; then
        printf '\nbadgerServiceMode: tee\n' >> "$config_file"
    fi
    : > "$command_log"
    before=$(cksum "$config_file")
    result=0
    pull_configured_badger_image "$test_dir" 2> "$test_dir/error" || result=$?
    [[ "$result" == "$expected_result" ]]
    [[ "$(cat "$command_log")" == "$expected_image" ]]
    [[ "$(cksum "$config_file")" == "$before" ]]
}

digest=sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
check_image 0 '' $'badgerServiceEnabled: false\nbadgerServiceImage: ghcr.io/dcnetio/badger-service:latest\n'
check_image 0 '' $'# badgerServiceEnabled: true\notherbadgerServiceEnabled: true\n'
check_image 0 'registry.example:5000/team/badger-service:v2.1' $'  badgerServiceEnabled: "true" # enabled\n  badgerServiceImage: \'registry.example:5000/team/badger-service:v2.1\' # pinned\n'
check_image 0 "ghcr.io/dcnetio/badger-service@$digest" "badgerServiceEnabled: true
badgerServiceImage: ghcr.io/dcnetio/badger-service@$digest # pinned
"
check_image 0 "badger-service:v2@$digest" "badgerServiceEnabled: 'true'
badgerServiceImage: \"badger-service:v2@$digest\"
"
for invalid_image in '' 'badger-service' 'badger-service:latest' 'localhost:5000/badger-service' 'badger-service@sha256:abc' 'badger-service:v2;echo' 'badger-service:v2#comment' 'https://registry.example/badger-service:v2' 'Badger-service:v2' '[badger-service:v2]' '"badger-service:v2" trailing'; do
    check_image 1 '' "badgerServiceEnabled: true
badgerServiceImage: $invalid_image
"
done
check_image 1 '' $'badgerServiceEnabled: true\n'
check_image 1 '' $'badgerServiceEnabled: true\nbadgerServiceImage: badger-service:v2\nbadgerServiceImage: badger-service:v3\n'
check_image 1 '' $'badgerServiceEnabled: false\nbadgerServiceEnabled: true\nbadgerServiceImage: badger-service:v2\n'
check_image 1 '' $'badgerServiceEnabled: \n'
check_image 1 '' $'badgerServiceEnabled: trueish\n'
check_image 1 '' $'badgerServiceEnabled: true\nbadgerServiceImage: "badger-service:v2\n'
check_image 0 'badger-service:v2' $'badgerServiceEnabled: true\nbadgerServiceMode: native\nbadgerServiceImage: badger-service:v2\n'
check_image 0 'badger-service:v2' $'badgerServiceEnabled: true\nbadgerServiceMode: auto\nbadgerServiceImage: badger-service:v2\nbadgerServiceNativeImage: ignored:v3\n'
check_image 1 '' $'badgerServiceEnabled: true\nbadgerServiceMode: invalid\nbadgerServiceImage: badger-service:v2\n'
check_image 1 '' $'badgerServiceEnabled: true\nbadgerServiceMode: native\nbadgerServiceNativeImage: obsolete:v2\n'
check_image 1 '' $'badgerServiceEnabled: true\nbadgerServiceMode: native\nbadgerServiceImage: badger-service:latest\n'
pull_failure=1
check_image 1 'badger-service:v2' $'badgerServiceEnabled: true\nbadgerServiceImage: badger-service:v2\n'


failure_mode=''
systemctl() {
    printf 'systemctl %s\n' "$*" >> "$command_log"
    [[ "$1" != "$failure_mode" ]]
}
/mock/bin/dc() {
    printf 'dc %s\n' "$*" >> "$command_log"
    [[ "$failure_mode" != cli ]]
}
docker() {
    printf 'docker %s\n' "$*" >> "$command_log"
    case "$1" in
        ps)
            [[ "$failure_mode" != list ]] || return 1
            [[ "$4" =~ ^name=\^/(dcstorage|badger-service|dcupgrade|dcchain|dcpccs|teereportserver)\$$ ]] || return 99
            if [[ "$failure_mode" != absent ]]; then printf '%s\n' mock-id; fi
            ;;
        stop) [[ "$failure_mode" != docker-stop ]] ;;
        inspect)
            [[ "$failure_mode" != inspect ]] || return 1
            if [[ "$failure_mode" == running ]]; then printf '%s\n' true; else printf '%s\n' false; fi
            ;;
        *) return 99 ;;
    esac
}

check_shutdown() {
    local expected_result="$1" result=0
    failure_mode="$2"
    : > "$command_log"
    stop_dc_for_uninstall /mock 2> "$test_dir/error" || result=$?
    [[ "$result" == "$expected_result" ]]
    [[ "$(head -n 1 "$command_log")" == 'systemctl stop dc.service' ]]
}
check_shutdown 0 ''
[[ "$(sed -n '2p' "$command_log")" == 'systemctl disable dc.service' ]]
[[ "$(sed -n '3p' "$command_log")" == 'dc stop all' ]]
[[ $(awk '/^docker stop / {count++} END {print count}' "$command_log") == 6 ]]
[[ $(awk '/^docker inspect / {count++} END {print count}' "$command_log") == 6 ]]
check_shutdown 0 absent
for failure_mode in stop disable cli list docker-stop inspect running; do
    check_shutdown 1 "$failure_mode"
    case "$failure_mode" in
        stop) [[ $(wc -l < "$command_log") -eq 1 ]] ;;
        disable) [[ $(wc -l < "$command_log") -eq 2 ]] ;;
        cli) [[ $(wc -l < "$command_log") -eq 3 ]] ;;
    esac
done

prepare_install_sources cn jammy amd64 "$test_dir/install.list"
[[ $(wc -l < "$test_dir/install.list") -eq 4 ]]
! grep -Eq 'proposed|deb-src|archive.ubuntu.com' "$test_dir/install.list"
grep -q 'https://mirrors.aliyun.com/ubuntu jammy-security' "$test_dir/install.list"
prepare_install_sources en noble amd64 "$test_dir/install.list"
grep -q 'https://security.ubuntu.com/ubuntu noble-security' "$test_dir/install.list"
! prepare_install_sources en noble arm64 "$test_dir/install.list" 2>/dev/null
sudo() { printf '%s\n' "$@" > "$command_log"; }
dc_apt_sources="$test_dir/install.list"
dc_apt update
grep -Fxq "Dir::Etc::sourcelist=$dc_apt_sources" "$command_log"
grep -Fxq 'Dir::Etc::sourceparts=-' "$command_log"

jq() { cat; }
curl() {
    case "$*" in
        *'/token?'*) printf '%s\n' token ;;
        *'/tags/list'*)
            [[ "$*" == *'Authorization: Bearer token'* ]]
            [[ "$tag_mode" != fallback ]] || return 22
            printf '%s\n' v0.0.9 v0.0.149 latest ;;
        *ghcr.dcnetio.cloud*) printf '%s\n' "$fallback_tag" ;;
        *) return 99 ;;
    esac
}
tag_mode=primary
fallback_tag=''
get_docker_newesttag_list dcnetio/dcstorage
[[ "$newest_docker_tag" == v0.0.149 ]]
tag_mode=fallback
fallback_tag=0.2.1
get_docker_newesttag_list dcnetio/dcstorage
[[ "$newest_docker_tag" == latest ]]
for fallback_tag in '<html>Bad gateway</html>' '502 Bad Gateway' '' 'v1;echo'; do
    get_docker_newesttag_list dcnetio/dcstorage 2> "$test_dir/error"
    [[ "$newest_docker_tag" == latest ]]
done

pull_failure=0
docker() {
    [[ "$1" == pull ]] || return 99
    printf '%s\n' "$2" >> "$command_log"
    return "$pull_failure"
}
printf '%s\n' 'pccsImage: registry.example/pccs:v1' 'chainImage: registry.example/chain:v2' \
    'upgradeImage: registry.example/upgrade:v3' 'nodeImage: registry.example/storage:v4' > "$config_file"
: > "$command_log"
pull_existing_images "$test_dir"
[[ $(wc -l < "$command_log") -eq 4 ]]
printf '%s\n' 'teeReportServerImage: ""' >> "$config_file"
: > "$command_log"
pull_existing_images "$test_dir"
[[ $(wc -l < "$command_log") -eq 4 ]]
grep -Fxq 'teeReportServerImage: ""' "$config_file"
before=$(cksum "$config_file")
pull_failure=1
! pull_existing_images "$test_dir"
[[ "$(cksum "$config_file")" == "$before" ]]
printf '%s\n' 'nodeImage: https://invalid/image' >> "$config_file"
: > "$command_log"
! pull_existing_images "$test_dir" 2> "$test_dir/error"
[[ ! -s "$command_log" ]]
bash -n "$scripts_dir/../install.sh"
bash "$scripts_dir/../install.sh" --help > "$test_dir/help"
grep -q -- '--overwrite-config' "$test_dir/help"
! bash "$scripts_dir/../install.sh" --registry invalid > "$test_dir/error"

region=cn
fallback_tag=2.3.4
get_docker_newesttag_list dcnetio/dcstorage
[[ "$newest_docker_tag" == latest ]]
region=en

# Exercise both regional branches, including partial pull failure.
get_docker_newesttag_list() { newest_docker_tag=1.2.3; }
fail_image=''
docker() {
    [[ "$1" == pull ]] || return 99
    printf '%s\n' "$2" >> "$command_log"
    [[ "$2" != *"$fail_image"* || -z "$fail_image" ]]
}
for image_region in cn en; do
    printf '%s\n' 'nodeImage: original:v1' 'badgerServiceEnabled: false' > "$config_file"
    before=$(cksum "$config_file")
    fail_image=dcstorage
    : > "$command_log"
    if [[ "$image_region" == cn ]]; then
        ! install_docker_images_cn "$test_dir" 2> "$test_dir/error"
    else
        ! install_docker_images "$test_dir" 2> "$test_dir/error"
    fi
    [[ "$(cksum "$config_file")" == "$before" ]]
    fail_image=''
    : > "$command_log"
    if [[ "$image_region" == cn ]]; then
        install_docker_images_cn "$test_dir"
        expected_registry=registry.cn-hangzhou.aliyuncs.com/dcproxy
    else
        install_docker_images "$test_dir"
        expected_registry=ghcr.io/dcnetio
    fi
    [[ $(wc -l < "$command_log") -eq 5 ]]
    grep -Fxq "nodeImage: $expected_registry/dcstorage:1.2.3" "$config_file"
    grep -Fxq "teeReportServerImage: ghcr.io/dcnetio/dcteereportserver:0.1.2" "$config_file"

    printf '%s\n' 'teeReportServerImage: ""' 'badgerServiceEnabled: false' > "$config_file"
    : > "$command_log"
    install_regional_images "$test_dir" "$expected_registry"
    [[ $(wc -l < "$command_log") -eq 4 ]]
    grep -Fxq 'teeReportServerImage: ""' "$config_file"
    ! grep -q dcteereportserver "$command_log"
done
! compgen -G "$test_dir/.images.*" >/dev/null

printf '%s\n' 'Script safety checks passed (mock commands only).'