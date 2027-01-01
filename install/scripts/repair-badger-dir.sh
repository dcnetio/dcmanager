#!/usr/bin/env bash
# Run on the Docker host. Does not start or stop any service.
set -euo pipefail
trap 'echo "修复失败，行号 ${LINENO}，命令 $BASH_COMMAND" >&2' ERR

fail() {
    echo "$*" >&2
    exit 1
}

[[ $# == 0 || ( $# == 1 && $1 == --check ) ]] || fail "用法: bash $0 [--check]"
getent group dcnetio >/dev/null || fail '缺少 dcnetio 组，请先按升级指南创建用户组。'

dir=/run/dcnetio
conf=/etc/tmpfiles.d/dcnetio-badger.conf
rule='d /run/dcnetio 2710 root dcnetio -'
[[ ! -L "$dir" && ( ! -e "$dir" || -d "$dir" ) ]] || fail "$dir 必须是普通目录，请先检查现有路径。"
if [[ ${1:-} == --check ]]; then
    result=0
    if [[ ! -d "$dir" || $(stat -c '%a %U:%G' "$dir") != '2710 root:dcnetio' ]]; then
        echo "$dir 缺失或权限异常" >&2
        result=1
    fi
    if [[ -L "$conf" || ! -f "$conf" || $(cat "$conf") != "$rule" ]]; then
        echo "$conf 缺失或与默认规则不符" >&2
        result=1
    fi
    if [[ $result == 0 ]]; then echo '目录和开机规则正常'; fi
    exit "$result"
fi
[[ $(id -u) == 0 ]] || fail "请使用 sudo bash $0"
[[ ! -L "$conf" ]] || fail "$conf 是符号链接，已保留，请手动核对。"
if [[ -e "$conf" ]]; then
    [[ -f "$conf" && $(cat "$conf") == "$rule" ]] || fail "$conf 与默认规则不同，已保留，请手动核对。"
fi
echo '[1/2] 检查 Docker 挂载目录'
if [[ ! -d "$dir" ]] || [[ $(stat -c '%a %U:%G' "$dir") != '2710 root:dcnetio' ]]; then
    install -d -o root -g dcnetio -m 2710 "$dir"
fi
stat -c '%a %U:%G %n' "$dir"
[[ $(stat -c '%a %U:%G' "$dir") == '2710 root:dcnetio' ]] || fail '目录权限异常，请检查宿主机。'

echo '[2/2] 检查开机创建规则'
if [[ ! -e "$conf" ]]; then
    [[ -d /etc/tmpfiles.d ]] || install -d -m 0755 /etc/tmpfiles.d
    (umask 022; set -C; printf '%s\n' "$rule" > "$conf")
fi
command -v systemd-tmpfiles >/dev/null || fail '目录已创建，但未找到 systemd-tmpfiles，无法验证开机规则。'
systemd-tmpfiles --create "$conf"
[[ $(stat -c '%a %U:%G' "$dir") == '2710 root:dcnetio' ]] || fail '应用开机规则后权限异常。'
echo '目录和规则检查通过。请用原运维账号执行 dc status badger。'
