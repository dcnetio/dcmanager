#!/bin/bash

set -Ee -o pipefail
trap 'echo "Installation failed at line $LINENO; fix the reported error and rerun. Any stopped dc.service remains stopped; configuration snapshots are under /opt/dcnetio/config-backup.*." >&2' ERR

localbasedir=$(cd "$(dirname "$0")" && pwd)
localscriptdir=$localbasedir/scripts
localbindir=$localbasedir/bin
installdir=/opt/dcnetio
installbindir=$installdir/bin
installetcdir=$installdir/etc
datadir=$installdir/data
disksdir=$installdir/disks
uninstallscript=$localscriptdir/uninstall.sh
source "$localscriptdir/init.sh"
region="en"

help() {
    echo 'Usage: sudo ./install.sh [--registry cn|en] [--overwrite-config]'
}
overwrite_config=false
while [[ $# -gt 0 ]]; do
    case "$1" in
        --registry)
            [[ "$2" == cn || "$2" == en ]] || { help; exit 1; }
            region="$2"; shift 2 ;;
        --overwrite-config) overwrite_config=true; shift ;;
        --help|-h) help; exit 0 ;;
        *) help; exit 1 ;;
    esac
done
if [[ $(id -u) -ne 0 ]]; then
    echo 'Please run with sudo!' >&2
    exit 1
fi
source /etc/os-release
if [[ "$ID" != ubuntu || -z "$VERSION_CODENAME" || "$(uname -m)" != x86_64 ]]; then
    echo 'This installer requires Ubuntu amd64.' >&2
    exit 1
fi
USERNAME="${SUDO_USER:-$(id -un)}"
getent passwd "$USERNAME" >/dev/null
if ! getent group dcnetio >/dev/null; then groupadd dcnetio; fi
if ! id dcnetio >/dev/null 2>&1; then
    useradd -m -g dcnetio -s /bin/bash dcnetio
    passwd -l dcnetio
fi
usermod -a -G dcnetio dcnetio
usermod -a -G dcnetio "$USERNAME"

BEGINTIME=$(date "+%Y-%m-%d %H:%M:%S")
echo $BEGINTIME '>>  start dc  node install...'
if [[ -f /etc/needrestart/needrestart.conf ]]; then
    sed -i "/#\$nrconf{restart} = 'i';/s/.*/\$nrconf{restart} = 'a';/" /etc/needrestart/needrestart.conf
fi
[[ -f "$localbindir/dc" ]] || { echo 'Missing packaged dc binary.' >&2; exit 1; }
install -d -m 755 "$installetcdir"
exec 9>"$installdir/.install.lock"
flock -n 9 || { echo 'Another installation or uninstall is running.' >&2; exit 1; }
dc_apt_sources="$installetcdir/install-apt.list"
prepare_install_sources "$region" "$VERSION_CODENAME" amd64 "$dc_apt_sources"
install_base_depenencies "$region"
install -d -m 775 "$installbindir" "$datadir" "$disksdir"
# Existing managers must not reconcile containers while configuration is replaced.
if systemctl is-active --quiet dc.service; then
    systemctl stop dc.service
fi
exec 8>>"$datadir/.lifecycle.lock"
flock -x 8
backup_dir=$(mktemp -d "$installdir/config-backup.XXXXXXXX")
cp -a "$installetcdir/." "$backup_dir/"
echo "Configuration snapshot: $backup_dir"
preserve_config=false
if [[ -f "$installetcdir/manage_config.yaml" ]]; then
    if [[ "$overwrite_config" == true ]]; then
        echo "Existing configuration backed up to $backup_dir"
        cp -rf "$localbasedir/etc/." "$installetcdir/"
    else
        preserve_config=true
        echo 'Keeping existing configuration and image references (use --overwrite-config to replace them with a backup).'
        cp -f "$localbasedir/etc/dc.bash_completion" "$localbasedir/etc/dc.service" "$installetcdir/"
    fi
else
    cp -rf "$localbasedir/etc/." "$installetcdir/"
fi
if [[ "$preserve_config" == false ]]; then
    sed -i "s/^registry:.*/registry: $region/" "$installetcdir/manage_config.yaml"
fi

install_sgx_env

install_docker
if [[ "$preserve_config" == true ]]; then
    pull_existing_images "$installetcdir"
elif [[ "$region" == cn ]]; then
    install_docker_images_cn "$installetcdir"
else
    install_docker_images "$installetcdir"
fi
# Replace the executable only after dependency and image preparation succeeds.
install -m 755 "$localbindir/dc" "$installbindir/dc.new"
mv -f "$installbindir/dc.new" "$installbindir/dc"
install -m 755 "$uninstallscript" "$installbindir/uninstall.sh"
install -d -m 755 /usr/local/bin
if [[ -e /usr/local/bin/dc && ! -L /usr/local/bin/dc ]]; then
    command_backup=$(mktemp /usr/local/bin/dc.backup.XXXXXXXX)
    cp -a /usr/local/bin/dc "$command_backup"
    echo "Existing local command backed up to $command_backup"
fi
ln -sfn "$installbindir/dc" /usr/local/bin/dc
#set command completion
sudo mkdir -p /etc/bash_completion.d
sudo cp "$installetcdir/dc.bash_completion" /etc/bash_completion.d/dc
sudo chmod +x /etc/bash_completion.d/dc
#set systemd service
sudo cp $installetcdir/dc.service /etc/systemd/system/dc.service
sudo chmod +x /etc/systemd/system/dc.service
install -d -m 755 /etc/tmpfiles.d
printf '%s\n' 'd /run/dcnetio 2710 root dcnetio -' > /etc/tmpfiles.d/dcnetio-badger.conf
systemd-tmpfiles --create /etc/tmpfiles.d/dcnetio-badger.conf
sudo systemctl daemon-reload
sudo systemctl enable dc.service

sudo chown dcnetio:dcnetio "$installdir" "$datadir" "$disksdir"
sudo chown -R dcnetio:dcnetio "$installetcdir"
if [[ -e "$installdir/log" ]]; then
    sudo chown dcnetio:dcnetio "$installdir/log"
fi
sudo chmod 775 "$installdir" "$disksdir"
sudo chmod 2775 "$datadir"
for state_file in .lifecycle.lock .cmdstate .cmdstate.generation .dcupgradedaemon .badgerserviceinstance; do
    if [[ -e "$datadir/$state_file" ]]; then
        sudo chown dcnetio:dcnetio "$datadir/$state_file"
        sudo chmod 660 "$datadir/$state_file"
    fi
done
sudo chmod 750 "$installetcdir"
sudo chmod 640 "$installetcdir/"*.yaml
flock -u 8
exec 8>&-
sudo systemctl restart dc.service
sudo systemctl is-active --quiet dc.service
ENDTIME=$(date "+%Y-%m-%d %H:%M:%S")
echo $ENDTIME '>>  end dc  node install...'
start_seconds=$(date --date="$BEGINTIME" +%s);
end_seconds=$(date --date="$ENDTIME" +%s);
echo "install time : "$((end_seconds-start_seconds))"s"
echo -e ${GREEN} "Please run '. /etc/bash_completion; newgrp docker; newgrp dcnetio' to enable command completion and refresh user group" ${NC}


