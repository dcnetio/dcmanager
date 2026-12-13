#!/bin/bash

function stop_dc_for_uninstall(){
    local container_name container_ids running
    if ! systemctl stop dc.service; then
        echo "Failed to stop dc.service; uninstall aborted" >&2
        return 1
    fi
    if ! systemctl disable dc.service; then
        echo "Failed to disable dc.service; uninstall aborted" >&2
        return 1
    fi
    if ! "$1/bin/dc" stop all; then
        echo "Failed to stop dc; uninstall aborted" >&2
        return 1
    fi
    for container_name in dcstorage badger-service dcupgrade dcchain dcpccs teereportserver; do
        if ! container_ids=$(docker ps -a --filter "name=^/${container_name}$" -q); then
            echo "Failed to list $container_name; uninstall aborted" >&2
            return 1
        fi
        if [ -n "$container_ids" ]; then
            if ! docker stop "$container_name"; then
                echo "Failed to stop $container_name; uninstall aborted" >&2
                return 1
            fi
        fi
    done
    for container_name in dcstorage badger-service dcupgrade dcchain dcpccs teereportserver; do
        if ! container_ids=$(docker ps -a --filter "name=^/${container_name}$" -q); then
            echo "Failed to list $container_name; uninstall aborted" >&2
            return 1
        fi
        if [ -n "$container_ids" ]; then
            if ! running=$(docker inspect --format '{{.State.Running}}' "$container_name"); then
                echo "Failed to inspect $container_name; uninstall aborted" >&2
                return 1
            fi
            if [ "$running" != false ]; then
                echo "$container_name is not confirmed stopped; uninstall aborted" >&2
                return 1
            fi
        fi
    done
}

set -e -o pipefail
installdir=/opt/dcnetio
if [ "$(id -u)" -ne 0 ]; then
    echo "Please run with sudo!"
    exit 1
fi
if [ -d $installdir ] && [ -d $installdir/bin ]; then
    exec 9>"$installdir/.install.lock"
    flock -n 9 || { echo 'Another installation or uninstall is running.' >&2; exit 1; }
    echo "Uninstalling dc..."
    echo "Stopping dc..."
    stop_dc_for_uninstall "$installdir" || exit 1
    mkdir -p "$installdir/data"
    exec 8>>"$installdir/data/.lifecycle.lock"
    flock -x 8
    echo "Removing dc..."
    for container_name in dcstorage dcupgrade badger-service dcchain dcpccs teereportserver; do
        existFlag=$(docker ps -a --filter "name=^/${container_name}$" -q)
        if [ -n "$existFlag" ]; then
            docker rm "$container_name"
        fi
    done
    # Image layers and named volumes may contain operator data or be shared.
    echo 'Keeping Docker images, volumes, and node data for recovery.'
    rm -f /etc/tmpfiles.d/dcnetio-badger.conf
    rm -f /etc/systemd/system/dc.service
    systemctl daemon-reload
    rm -f "$installdir/bin/dc" "$installdir/bin/uninstall.sh"
    for command_path in /usr/local/bin/dc /usr/bin/dc; do
        if [[ -L "$command_path" && "$(readlink "$command_path")" == "$installdir/bin/dc" ]]; then
            rm -f "$command_path"
        fi
    done
    rm -f /etc/bash_completion.d/dc
    echo "Uninstalling dc done."
 else
    echo "dc is not installed!"
fi

