#!/bin/bash
GREEN='\033[0;32m'
RED='\033[0;31m'
NC='\033[0m' # No Color

function version_gt() { test "$(echo "$@" | tr " " "\n" | sort -V | head -n 1)" != "$1"; }
function version_le() { test "$(echo "$@" | tr " " "\n" | sort -V | head -n 1)" == "$1"; }
function version_lt() { test "$(echo "$@" | tr " " "\n" | sort -rV | head -n 1)" != "$1"; }
function version_ge() { test "$(echo "$@" | tr " " "\n" | sort -rV | head -n 1)" == "$1"; }


# Limit package operations to installer-owned sources; leave host repositories untouched.
function dc_apt(){
    sudo apt-get -o "Dir::Etc::sourcelist=$dc_apt_sources" \
        -o 'Dir::Etc::sourceparts=-' -o 'APT::Get::List-Cleanup=0' \
        -o 'APT::Update::Error-Mode=any' "$@"
}

function prepare_install_sources(){
    local region="$1" codename="$2" architecture="$3" target="$4" mirror security
    [[ "$codename" =~ ^[a-z]+$ ]] || return 1
    [[ "$architecture" == amd64 ]] || { echo 'Only amd64 hosts are supported.' >&2; return 1; }
    mirror=https://archive.ubuntu.com/ubuntu
    security=https://security.ubuntu.com/ubuntu
    if [[ "$region" == cn ]]; then
        mirror=https://mirrors.aliyun.com/ubuntu
        security="$mirror"
    fi
    printf 'deb %s %s main restricted universe multiverse\ndeb %s %s-updates main restricted universe multiverse\ndeb %s %s-security main restricted universe multiverse\ndeb %s %s-backports main restricted universe multiverse\n' \
        "$mirror" "$codename" "$mirror" "$codename" "$security" "$codename" "$mirror" "$codename" > "$target"
    chmod 644 "$target"
}

##Necessary software installation
function install_base_depenencies(){
    echo 'Installing dependencies using installer-owned Ubuntu sources...'
    dc_apt update || { echo 'Ubuntu package index update failed; check network and mirror availability.' >&2; return 1; }
    dc_apt install -y build-essential libssl-dev dkms git jq curl wget ca-certificates gnupg
}

 ## 2.0 sgx driver installation
function install_sgx_env(){
    # Check the kernel version. For version 5.11 or above, the system has the sgx driver installed by default.
    VERSION=$(uname -r | awk -F '-' '{print $1}')
     if version_lt $VERSION "5.11.0"; then #Ubuntu kernel version 5.11 and later comes with the sgx driver, no additional installation is required.
      echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.0   download and  install sgx_linux_x64_driver_1.41.bin' ${NC}
        if [ ! -x /opt/intel/sgxdriver ]; then
            sudo rm -rf sgx_linux_x64_driver_1.41.bin
            FILE=sgx_linux_x64_driver_1.41.bin
            if [[ ! -f "$FILE" ]]; then
                wget https://download.01.org/intel-sgx/sgx-dcap/1.12/linux/distro/ubuntu20.04-server/sgx_linux_x64_driver_1.41.bin
            fi
            result=$(echo '381c32da43ad500bac104601341c8f53f63e4e6f507259b463fa920b3e67bc4f sgx_linux_x64_driver_1.41.bin' | sha256sum -c | grep -e 'OK' -e '成功')
            if [[ $result = "" ]]; then 
                echo -e ${RED} "2.0. sgx_linux_x64_driver_1.41.bin checksum failed" ${NC} && exit 1
            fi
            chmod +x sgx_linux_x64_driver_1.41.bin
            sudo ./sgx_linux_x64_driver_1.41.bin
            if [ $? -ne 0 ]; then
                echo -e ${RED} "2.0  install sgx_linux_x64_driver_1.41.bin failed" ${NC}  && exit 1
            fi
            sudo rm -rf sgx_linux_x64_driver_1.41.bin

        else
            echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.0  ******* sgx_driver aleady installed ********' ${NC}
        fi
    fi
    ## 2.1 queto provider installation
    echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.1   install Intel SGX signing key' ${NC}
    FILE=intel-sgx-deb.key
    if [[ ! -f "$FILE" ]]; then
        wget  https://download.01.org/intel-sgx/sgx_repo/ubuntu/intel-sgx-deb.key
    fi
    sudo gpg --batch --yes --dearmor -o /usr/share/keyrings/dc-intel-sgx.gpg intel-sgx-deb.key
    sudo chmod 644 /usr/share/keyrings/dc-intel-sgx.gpg
    echo "deb [arch=amd64 signed-by=/usr/share/keyrings/dc-intel-sgx.gpg] https://download.01.org/intel-sgx/sgx_repo/ubuntu $VERSION_CODENAME main" >> "$dc_apt_sources"
    dc_apt update -y
    if [ $? -ne 0 ]; then
        echo -e ${RED} "apt-get update failed" ${NC}  && exit 1
    fi
    sudo rm -rf intel-sgx-deb.key
    dc_apt install -y  libsgx-enclave-common libsgx-dcap-ql
    ## 2.2 libsgx-dcap-default-qpl installation
    echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.2   download and  install libsgx-dcap-default-qpl' ${NC}
    dc_apt install -y libsgx-dcap-default-qpl
    if [ $? -ne 0 ]; then
        echo -e ${RED} "2.2   download and  install libsgx-dcap-default-qpl failed" ${NC} && exit 1
    fi
    sudo ln -sfn /usr/lib/x86_64-linux-gnu/libdcap_quoteprov.so.1 /usr/lib/x86_64-linux-gnu/libdcap_quoteprov.so
    if [[ ! -f /etc/sgx_default_qcnl.conf ]]; then
        cat > /etc/sgx_default_qcnl.conf <<'QCNL'
{
  "pccs_url": "https://localhost:8081/sgx/certification/v4/",
  "use_secure_cert": false,
  "pccs_api_version": "3.1",
  "retry_times": 6,
  "retry_delay": 10,
  "pck_cache_expire_hours": 168,
  "verify_collateral_cache_expire_hours": 168
}
QCNL
    fi
    ## 2.4  libsgx-enclave-common installation
    echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.4   download and  install libsgx-enclave-common' ${NC}
    dc_apt -y install  --no-install-recommends libsgx-enclave-common
    if [ $? -ne 0 ]; then
        echo -e ${RED} "2.4   download and  install libsgx-enclave-common failed" ${NC}  && exit 1
    fi
    ## 2.5  libsgx-quote-ex installation
    echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.5   download and  install libsgx-quote-ex' ${NC}
    dc_apt -y install libsgx-quote-ex
    if [ $? -ne 0 ]; then
        echo -e ${RED} "2.5   download and  install libsgx-quote-ex failed" ${NC}  && exit 1
    fi
  
    if version_lt   $VERSION "5.11.0"; then
        ## 2.6 Check whether the sgx related drivers and software are installed successfully
        echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.6   check if sgx env init success' ${NC}
        /sbin/modprobe intel_sgx
        if [ $? -ne 0 ]; then
            echo -e ${RED} "2.6   modprobe intel_sgx failed,please confirm that sgx in the bios has been correctly enabled" ${NC}  && exit 1
        fi
        echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.6   sgx env init success' ${NC}
    fi
    ## 2.7 Install sgx pck id retrieval tool
    echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.7   download and  install sgx-pck-id-retrieval-tool' ${NC}
    if ! dc_apt -y install sgx-pck-id-retrieval-tool; then
        echo -e ${RED} "2.7   download and  install sgx-pck-id-retrieval-tool failed" ${NC} 
    else
        echo -e ${GREEN} $(date '+%Y-%m-%d %H:%M:%S') '>>  2.7   download and  install sgx-pck-id-retrieval-tool success' ${NC}
        # Update configuration
        sudo sed -i "s/#PCCS_URL=https:\/\/localhost:8081\/sgx\/certification\/v4\/platforms/PCCS_URL=https:\/\/localhost:8081\/sgx\/certification\/v4\/platforms/"  /opt/intel/sgx-pck-id-retrieval-tool/network_setting.conf
        sudo sed -i "s/#USE_SECURE_CERT=TRUE/USE_SECURE_CERT=FALSE/"  /opt/intel/sgx-pck-id-retrieval-tool/network_setting.conf
        sudo sed -i "s/#user_token =[ ]*/user_token =\$Dcnetio_user0\$/"  /opt/intel/sgx-pck-id-retrieval-tool/network_setting.conf
        sudo sed -i "s/#proxy_type[ ]*= direct/proxy_type    = direct/"  /opt/intel/sgx-pck-id-retrieval-tool/network_setting.conf
    fi  
    
}

## 3.0 docker installation
function install_docker(){
    local mirror=https://download.docker.com/linux/ubuntu key_file
    [[ "$region" != cn ]] || mirror=https://mirrors.aliyun.com/docker-ce/linux/ubuntu
    if command -v snap >/dev/null 2>&1 && snap list docker >/dev/null 2>&1; then
        echo 'Snap Docker is unsupported for DC bind mounts; migrate it before installing.' >&2
        return 1
    fi
    if ! command -v docker >/dev/null 2>&1; then
        key_file=$(mktemp) || return 1
        if ! curl -fsSL --connect-timeout 15 --max-time 60 "$mirror/gpg" -o "$key_file"; then
            rm -f "$key_file"
            return 1
        fi
        gpg --batch --yes --dearmor -o /usr/share/keyrings/dc-docker.gpg "$key_file"
        rm -f "$key_file"
        chmod 644 /usr/share/keyrings/dc-docker.gpg
        printf 'deb [arch=amd64 signed-by=/usr/share/keyrings/dc-docker.gpg] %s %s stable\n' "$mirror" "$VERSION_CODENAME" >> "$dc_apt_sources"
        dc_apt update
        dc_apt install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
    fi
    if ! getent group docker >/dev/null; then groupadd docker; fi
    usermod -a -G docker "$USERNAME"
    systemctl enable --now docker.service
}

function install_docker_cn(){
    install_docker
}


newest_docker_tag="latest"

#get docker tag list from ghcr.io
function valid_docker_tag(){
    [[ "$1" =~ ^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$ ]]
}

function get_docker_newesttag_list(){
    local repository="$1" token tags candidate
    newest_docker_tag=latest
    if token=$(curl -fsSL --connect-timeout 10 --max-time 30 "https://ghcr.io/token?scope=repository:$repository:pull" | jq -er '.token'); then
        if tags=$(curl -fsSL --connect-timeout 10 --max-time 30 -H "Authorization: Bearer $token" "https://ghcr.io/v2/$repository/tags/list" | jq -er '.tags[]'); then
            candidate=$(printf '%s\n' "$tags" | grep -E '^v?[0-9]+\.[0-9]+\.[0-9]+$' | sort -V | tail -n 1) || candidate=''
            if valid_docker_tag "$candidate"; then
                newest_docker_tag="$candidate"
                return 0
            fi
        fi
    fi
    echo "Unable to resolve a valid tag for $repository; using latest." >&2
}


function read_config_scalar(){
    awk -v key="$2" -v missing="${3:-}" -v quote="'" '
        $0 ~ "^[[:space:]]*" key "[[:space:]]*:" {
            count++
            value = $0
            sub("^[[:space:]]*" key "[[:space:]]*:[[:space:]]*", "", value)
            if (substr(value, 1, 1) == "\"" || substr(value, 1, 1) == quote) {
                delimiter = substr(value, 1, 1)
                value = substr(value, 2)
                closing = index(value, delimiter)
                if (!closing) { invalid = 1; next }
                suffix = substr(value, closing + 1)
                if (suffix !~ /^[[:space:]]*(#.*)?$/) { invalid = 1; next }
                value = substr(value, 1, closing - 1)
            } else {
                sub(/[[:space:]]+#.*$/, "", value)
                sub(/[[:space:]]+$/, "", value)
            }
            if ((value == "" && key != "teeReportServerImage") || value ~ /[[:space:]"\047\\]/) invalid = 1
            result = value
        }
        END {
            if (count > 1 || invalid) exit 1
            if (count == 1) print result
            else if (missing != "") print missing
        }
    ' "$1"
}

function pull_existing_images(){
    local config_file="$1/manage_config.yaml" field image component repository reference
    component='[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*'
    repository="(([a-z0-9]+([.-][a-z0-9]+)*)(:[0-9]+)?/)?${component}(/${component})*"
    reference="^${repository}(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127})?(@sha256:[a-fA-F0-9]{64})?$"
    for field in pccsImage chainImage upgradeImage nodeImage teeReportServerImage; do
        image=$(read_config_scalar "$config_file" "$field") || return 1
        if [[ -z "$image" && "$field" == teeReportServerImage ]]; then continue; fi
        if [[ ! "$image" =~ $reference ]]; then
            echo "Invalid $field in $config_file; correct the Docker image reference before retrying." >&2
            return 1
        fi
    done
    for field in pccsImage chainImage upgradeImage nodeImage teeReportServerImage; do
        image=$(read_config_scalar "$config_file" "$field") || return 1
        [[ -n "$image" ]] || continue
        echo "Pulling configured $field: $image"
        if ! docker pull "$image"; then
            echo "Failed to pull $field=$image from $config_file. Existing configuration was preserved; --registry changes installation mirrors, not existing image references. Verify that this repository and tag exist before correcting this field." >&2
            return 1
        fi
    done
    pull_configured_badger_image "$1"
}

function pull_configured_badger_image(){
    local config_file="$1/manage_config.yaml" enabled mode
    if ! enabled=$(read_config_scalar "$config_file" badgerServiceEnabled); then
        echo "Invalid or ambiguous badgerServiceEnabled in $config_file" >&2
        return 1
    fi
    case "$enabled" in
        ""|false) return 0 ;;
        true) ;;
        *) echo "badgerServiceEnabled must be true or false" >&2; return 1 ;;
    esac
    if ! mode=$(read_config_scalar "$config_file" badgerServiceMode); then
        echo "Invalid or ambiguous badgerServiceMode in $config_file" >&2
        return 1
    fi
    case "$mode" in
        ""|auto|tee|native) pull_badger_image_field "$config_file" badgerServiceImage ;;
        *) echo "badgerServiceMode must be auto, tee or native" >&2; return 1 ;;
    esac
}

function pull_badger_image_field(){
    local config_file="$1" field="$2" image repository component reference
    if ! image=$(read_config_scalar "$config_file" "$field"); then
        echo "Invalid or ambiguous $field in $config_file" >&2
        return 1
    fi
    component='[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*'
    repository="(([a-z0-9]+([.-][a-z0-9]+)*)(:[0-9]+)?/)?${component}(/${component})*"
    reference="^${repository}(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127})?(@sha256:[a-fA-F0-9]{64})?$"
    if [[ ! "$image" =~ $reference ]]; then
        echo "$field must be a valid Docker reference" >&2
        return 1
    fi
    if [[ "$image" != *@sha256:* ]]; then
        case "${image##*/}" in
            *:latest|*:*:*) echo "$field requires an explicit pin tag or digest; latest is disabled" >&2; return 1 ;;
            *:*) ;;
            *) echo "$field requires an explicit pin tag or digest" >&2; return 1 ;;
        esac
    fi
    if ! docker pull "$image"; then
        echo "Failed to pull configured Badger Service image: $image" >&2
        return 1
    fi
}

function set_config_scalar(){
    local config_file="$1" key="$2" value="$3" temporary
    temporary=$(mktemp "$config_file.XXXXXXXX") || return 1
    if ! awk -v key="$key" -v value="$value" '
        $0 ~ "^" key "[[:space:]]*:" { if (!seen++) print key ": " value; next }
        { print }
        END { if (!seen) print key ": " value }
    ' "$config_file" > "$temporary"; then
        rm -f "$temporary"
        return 1
    fi
    cat "$temporary" > "$config_file" || { rm -f "$temporary"; return 1; }
    rm -f "$temporary"
}

function install_regional_images(){
    local config_dir="$1" image_registry="$2" field name image staged
    staged=$(mktemp -d "$config_dir/.images.XXXXXXXX") || return 1
    cp "$config_dir/manage_config.yaml" "$staged/manage_config.yaml"
    for name in pccs dcchain dcupgrade dcstorage dcteereportserver; do
        case "$name" in
            pccs) field=pccsImage ;;
            dcchain) field=chainImage ;;
            dcupgrade) field=upgradeImage ;;
            dcstorage) field=nodeImage ;;
            dcteereportserver) field=teeReportServerImage ;;
        esac
        if [[ "$name" == dcteereportserver ]]; then
            image=$(read_config_scalar "$staged/manage_config.yaml" teeReportServerImage ghcr.io/dcnetio/dcteereportserver:0.1.2) || { rm -rf "$staged"; return 1; }
            [[ -n "$image" ]] || continue
        else
            get_docker_newesttag_list "dcnetio/$name"
            image="$image_registry/$name:$newest_docker_tag"
        fi
        echo "Pulling $field: $image"
        if ! docker pull "$image" || ! set_config_scalar "$staged/manage_config.yaml" "$field" "$image"; then
            echo "Failed to prepare $name; configuration unchanged." >&2
            rm -rf "$staged"
            return 1
        fi
    done
    if ! pull_configured_badger_image "$staged"; then
        rm -rf "$staged"
        return 1
    fi
    if ! cat "$staged/manage_config.yaml" > "$config_dir/manage_config.yaml"; then
        rm -rf "$staged"
        return 1
    fi
    rm -rf "$staged"
}

function install_docker_images(){
    install_regional_images "$1" ghcr.io/dcnetio
}

function install_docker_images_cn(){
    install_regional_images "$1" registry.cn-hangzhou.aliyuncs.com/dcproxy
}
