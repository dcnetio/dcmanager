# 升级 dcmanager 后恢复 Badger Service 运行目录

适用于已启用 Badger 分离模式的 Ubuntu 节点。请在每台运行 Docker 守护进程的宿主机上操作，使用平时执行 `dc` 的运维账号登录。首次从内置 Badger 切换到分离模式，请先按 [README 的首次迁移步骤](../README.md#manage-badger-service) 停止旧进程并验证快照，避免两个进程同时打开同一数据库。

## 什么时候需要处理

升级时只替换了 `dc` 可执行文件，或服务器重启后，执行 `dc start badger` 或 `dc start storage` 可能出现以下错误。

```text
invalid mount config for type "bind": bind source path does not exist: /run/dcnetio
```

Docker 创建容器前就需要这个宿主机目录。它用于共享 Unix socket，数据库仍在 `/opt/dcnetio/disks/ipfslite`。Ubuntu 的 `/run` 通常在重启后清空。新版安装脚本会写入开机创建规则，只替换二进制文件会跳过这一步。

新版 `dc.service` 每次启动前也会用固定的 tmpfiles 规则准备目录，只有这一步以 root 身份运行。守护进程继续使用 `dcnetio` 账号。只替换 `dc` 不会更新已安装的 systemd 单元，也不会安装开机规则。普通账号无法直接在 `/run` 下建目录，旧节点请执行一次下方修复脚本。脚本不替换服务单元，也不重启容器。

## 批量排查和修复

在新版安装包解压目录准备 `hosts.txt`，每行一个已配置 SSH 的目标主机名或别名。下面的命令仅检查当前目录权限和标准开机规则，规则缺失时即使节点现在正常运行也会提示。请另行核对 SSH 连接错误或自定义规则。

```bash
while IFS= read -r host || [ -n "$host" ]; do
    [ -n "$host" ] || continue
    echo "=== $host ==="
    ssh -o BatchMode=yes -- "$host" 'bash -s -- --check' < scripts/repair-badger-dir.sh || echo "$host 需要核查"
done < hosts.txt
```

将确认需要修复的主机单独列入 `repair-hosts.txt`。仅在这些主机已授权非交互 sudo 时使用以下命令，否则请登录后按第 1 步操作。无需重装节点。

```bash
while IFS= read -r host || [ -n "$host" ]; do
    [ -n "$host" ] || continue
    echo "=== $host ==="
    ssh -o BatchMode=yes -- "$host" 'sudo -n bash -s' < scripts/repair-badger-dir.sh || echo "$host 修复失败"
done < repair-hosts.txt
```

## 1. 在宿主机上修复

如果 `getent group dcnetio` 已有输出，且 `id -nG` 包含 `dcnetio`，请跳过用户组设置。仅在缺少用户组或成员时，以受信任的普通运维账号执行下面的命令，加入组后重新登录。

```bash
getent group dcnetio >/dev/null || sudo groupadd dcnetio
id -nG | tr ' ' '\n' | grep -qx dcnetio || sudo usermod -aG dcnetio "$(id -un)"
```

在 dcmanager 源码根目录运行[修复脚本](../install/scripts/repair-badger-dir.sh)。若使用包含该脚本的安装包，请在解压目录执行 `sudo bash scripts/repair-badger-dir.sh`。旧安装包或仅更新了 `dc` 的节点可使用第 2 步。

```bash
sudo bash install/scripts/repair-badger-dir.sh
```

脚本先检查已有规则。遇到自定义规则会保留文件并退出，核对前不会修改目录。检查通过后，它会准备目录并补齐缺失的规则。脚本不重启服务。成功后直接进入第 3 步。

## 2. 旧节点手动修复

请逐条执行。第一条直接创建 Docker 需要的目录，无需等到下次开机。

```bash
sudo install -d -o root -g dcnetio -m 2710 /run/dcnetio
stat -c '%a %U:%G %n' /run/dcnetio
```

应显示 `2710 root:dcnetio /run/dcnetio`。若目录创建失败，请先处理此处报错。目录的 setgid 位让新 socket 继承 `dcnetio` 组。native 模式依赖 Unix socket 权限控制访问，请勿使用 `chmod 777`。

下面的命令在规则文件缺失时写入规则，已有文件会保留。核对输出应为 `d /run/dcnetio 2710 root dcnetio -`，与[安装脚本](../install/install.sh) 一致。如果内容不同，请先检查自定义配置。

```bash
sudo mkdir -p /etc/tmpfiles.d
sudo test -e /etc/tmpfiles.d/dcnetio-badger.conf || echo 'd /run/dcnetio 2710 root dcnetio -' | sudo tee /etc/tmpfiles.d/dcnetio-badger.conf
cat /etc/tmpfiles.d/dcnetio-badger.conf
```

应用开机规则。正常时这条命令可能没有输出。若此处报错，当前手动创建的目录仍可使用，但下次重启前需解决规则问题。

```bash
sudo systemd-tmpfiles --create /etc/tmpfiles.d/dcnetio-badger.conf
```

## 3. 启动并验证

已配置分离模式且需要启动整个存储节点时，执行 `dc start storage`，dcmanager 会先启动 Badger Service。若仅需恢复独立服务，执行 `dc start badger`。两条命令按需选一。已正常运行的服务无需为此重启。

启动命令和日志命令可能持续显示容器日志。按 Ctrl+C 退出日志跟踪后，检查状态和默认 socket 路径。如果配置了其他 socket 文件名，请使用实际路径。

```bash
dc status badger
stat -c '%a %U:%G %n' /run/dcnetio/badger-service.sock
dc log badger 50
```

- 默认镜像新建的 socket 应显示 `660 root:dcnetio`。看到 `badger-service listening` 表示服务开始监听。
- 仅启动 Badger Service 时，数据库可以尚未打开。启动整个节点后，用 `dc status storage` 和 `dc log storage 100` 确认 DCStorage 已运行且出现 `ipfs lite store init success`。新开库时 Badger 日志可见 `Badger store opened successfully`，复用时可见 `Badger store already open`。
- 如果目录正确但仍提示 `permission denied`，先核对当前会话的用户组。旧版服务遗留的 `0600` socket 不会随目录修复自动更新，请在维护窗口按项目升级流程更新镜像并重启服务。`dc stop badger` 会先停止 DCStorage。
- 下次正常重启后再次检查目录和服务状态。若目录仍缺失，检查 `systemctl status systemd-tmpfiles-setup.service` 和 `journalctl -b -u systemd-tmpfiles-setup.service`。

如果目录已存在，Docker 仍报同一路径缺失，请用 `printenv DOCKER_HOST` 和 `docker info --format "{{.Name}}"` 核对实际 Docker 宿主机。dcmanager 使用 Docker 环境变量连接守护进程，还需要在本机访问服务 socket。

## 目录恢复了，容器仍在运行但 socket 不可用

开机规则通常在 Docker 启动前生效。新版 `dc.service` 在 Docker 之后启动，启动前的补建只能帮助后续重试。守护进程仅在已启用分离模式、且上次操作要求存储运行时自动恢复。请先确认 `dc status storage` 和 `dc status badger`，不要对计划停机的节点执行启动命令。

如果运行时删除并重建了目录，容器可能仍挂载旧目录。先等 Badger 完成启动，再检查日志。若持续提示 `running but socket unavailable`，在 Docker 宿主机比较以下两个目录的设备号和 inode。仅适用于正在运行的容器。

```bash
pid=$(docker inspect -f '{{.State.Pid}}' badger-service) &&
  [ "$pid" -gt 0 ] &&
  sudo stat -Lc '%d:%i %n' /run/dcnetio "/proc/$pid/root/run/dcnetio"
```

两组编号不同表示挂载指向不同目录。此时守护进程会保留现有会话。确认目录修复成功后，在维护窗口执行 `dc stop badger`，确认存储和 Badger 均已停止，再执行 `dc start storage` 并按第 3 步验证。编号一致时请先排查 socket 文件名、权限及 Badger 启动日志。不要删除运行中的 socket 或数据库锁文件。
