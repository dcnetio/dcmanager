# DCManager

**DCManager 是 DC（Decentralized Cloud，去中心化云）的节点管理工具。** 在一台 Ubuntu 服务器上，你可以用 `dc` 部署区块链节点、运行存储服务、查看节点身份和资源占用，也可以按内容标识符（CID）从 DC 网络下载文件。后台的 `dc.service` 负责检查 DCStorage 版本、协调升级，并在启用独立数据库服务时维护连接。

[首次部署](#首次部署) · [命令速查](#命令速查) · [下载与校验](#下载与校验) · [配置与数据](#配置与数据) · [自动升级](#自动升级) · [故障排查](#故障排查) · [English guide](install/Readme.md)

## DC 如何提供云服务

DC 将文件存储、数据库和消息服务交给分布在不同主机上的云服务节点。应用开发者通过 DAppSDK 或 gRPC 调用这些服务。节点运营者用 `dc` 管理本机提供的服务。

以一份共享文档为例，DCStorage 保存文件内容，DCChain 记录哪些节点持有它。拿到文档的 CID 后，运维人员可以用 `dc get` 在链上查找存储位置，从对应节点取回文件，再用 `dc checksum` 核对内容。

在支持 Intel SGX 的部署中，DCStorage 可以在可信执行环境（TEE）内处理数据。PCCS 提供证明所需的证书缓存，DCUpgrade 在升级时协助新版本接续使用节点密钥。开发者还可以用 DC_DebugEnv 在本地通过 Docker 搭建测试网络。

| 组件 | 在网络中的职责 | 在本机如何使用 |
| --- | --- | --- |
| DCChain | 基于 Substrate 的区块链，记录订阅、账户与数据的关联、存储位置和节点激励等共识信息 | `dc config` 选择普通节点或验证人模式，`dc log chain` 查看同步进度 |
| DCStorage | 向应用提供文件存储、数据库访问、消息路由与缓存，并将需要共识的信息提交到链上 | `dc start storage` 启动，`dc peerinfo` 查询本机节点身份 |
| DCManager | 管理本机 Docker 容器，协调启停、依赖检查和版本切换 | `dc` 执行操作，`dc.service` 在后台维护 |
| PCCS | 为 Intel SGX 证明提供证书缓存 | 启动存储时自动检查，`dc status pccs` 查看状态 |
| DCUpgrade | TEE 模式下，在新旧 DCStorage 实例之间协助交接节点密钥 | 升级时按需运行，`dc log upgrade` 跟踪进度 |
| Badger Service | 可选的独立数据库进程，独占访问 `ipfslite` 数据库 | 默认关闭，启用前阅读[首次迁移步骤](#manage-badger-service) |

只运行链节点时，完成首次配置后即可查看同步进度。需要提供存储服务时，再启动 DCStorage。验证人是 **DCChain 的角色**，运行存储服务无需选择验证人模式。

## 首次部署

### 1. 准备服务器

- 使用 Ubuntu 22.04 x86_64 和有 `sudo` 权限的运维账号。安装需要联网下载依赖和容器镜像。已通过 Snap 安装 Docker 的主机需先完成迁移。
- 按项目的 SGX 生产部署要求，在 BIOS 启用 Intel SGX 2.0，配置至少 64 GB EPC 并关闭 Secure Boot。非 SGX2 主机的运行方式见[配置与数据](#配置与数据)。
- 在 [Intel Provisioning Certification](https://api.portal.trustedservices.intel.com/provisioning-certification) 订阅并取得 PCCS API Key。首次配置时，若未保存密钥，交互程序会要求输入。
- 检查端口占用。容器使用主机网络，管理接口和链 RPC 应限制访问范围。

| 服务 | 默认或常用端口 |
| --- | --- |
| DCChain | `60666`（节点通信）、`9944`（RPC） |
| DCStorage | `6667`（本机管理）、`4006`、`4016`、`4026`（节点通信） |
| DCUpgrade / PCCS | `6666` / `8081` |
| 报告代理 | `8886`（按配置使用） |

### 2. 安装 DCManager

从 [Releases](https://github.com/dcnetio/dcmanager/releases) 获取部署包，或使用本地构建的 `dc-<版本>.tgz`。以下以 `v0.0.60` 为例，在部署包所在目录执行。若同时取得 `.sha256` 文件，可先运行 `sha256sum -c dc-v0.0.60.tgz.sha256`。

```bash
tar -xzf dc-v0.0.60.tgz
cd dc-v0.0.60
sudo ./install.sh --registry cn
```

`--registry cn` 使用国内镜像源，省略时默认使用国际源。安装脚本准备依赖、拉取镜像、创建 `/usr/local/bin/dc` 命令并启用 `dc.service`。**安装完成后重新登录**，让 `docker` 和 `dcnetio` 用户组生效。可执行 `id -nG` 检查组成员身份。

### 3. 配置并启动链节点

> **仅在首次初始化时执行。** 已配置过的节点再次运行 `dc config` 并确认继续，会移除 DCChain 容器并清空 `/opt/dcnetio/chaindata`。已有节点恢复运行请用 `dc start chain` 或 `dc start all`。

```bash
sudo /usr/local/bin/dc config
```

1. 普通节点输入 `n`。已准备参与验证的节点输入 `y`，程序将启用验证人模式和全量同步。
2. 按提示输入 PCCS API Key。配置写入后，程序自动启动 DCChain 并跟踪日志。
3. 按 `Ctrl+C` 退出日志跟踪，容器继续运行。加载新配置并确认链节点状态。

```bash
sudo systemctl restart dc.service
dc status chain
dc log chain 50
```

默认安装的配置文件只允许所有者写入，因此首次配置使用 `sudo`。完成配置后，日常查询和启停使用已加入上述用户组的账号。若看到 `please config chain first`，请先检查配置文件中的 `validatorFlag`。

### 4. 启动并验证存储服务

确认链节点完成同步后，启动存储服务。程序会检查 PCCS，按配置准备报告代理和 Badger Service，然后启动 DCStorage。

```bash
dc start storage
```

看到启动日志后按 `Ctrl+C`，逐项检查。

```bash
dc status
dc uniqueid
dc peerinfo
```

- `dc status` 应显示守护进程、DCChain、DCStorage 和 PCCS 为 `running`。未启用的 Badger Service 显示 `stopped` 是正常现象。
- `dc uniqueid` 应能读到 DCStorage 版本。TEE 节点还可核对 Enclave ID。
- `dc peerinfo` 返回本机的 Peer ID、公钥、账户和钱包地址。若容器已运行但身份查询失败，先用 `dc log storage 100` 查看初始化进度。

## 命令速查

### 启停服务

| 目标 | 启动 | 停止 | 操作范围 |
| --- | --- | --- | --- |
| 链节点 | `dc start chain` | `dc stop chain` | 单独管理 DCChain |
| 存储节点 | `dc start storage` | `dc stop storage` | 停止 DCStorage 和升级助手，保留独立 Badger、链节点与 PCCS |
| 独立数据库 | `dc start badger` | `dc stop badger` | 单独启动需先启用分离模式。停止时先停 DCStorage，再停 Badger 和升级助手 |
| 证书缓存 | `dc start pccs` | `dc stop pccs` | 若存储仍应运行，守护进程可能再次启动 PCCS |
| 整套节点 | `dc start all` | `dc stop all` | 启动时先链后存储。停止时依次处理存储、Badger、升级助手、链和 PCCS |

`dc stop all` 不会停掉 `dc.service` 或单独的报告代理。计划维护存储时，用 `dc stop storage` 记录停机意图。直接用 Docker 停容器可能触发守护进程重新拉起服务。

### 查看状态与日志

| 命令 | 用途 |
| --- | --- |
| `dc help` | 查看管理器版本、EPC 大小和命令帮助 |
| `dc status` 或 `dc status all` | 查看守护进程和各服务状态。也可单查 `storage`、`chain`、`pccs`、`badger` |
| `dc log storage 200` | 先显示最近 200 行，再跟踪新日志。服务名还可用 `chain`、`badger`、`upgrade`、`pccs` |
| `dc log chain 0` | 从容器本次启动时开始跟踪。省略行数时默认显示最近 100 行再跟踪 |
| `dc uniqueid` | 查看 DCManager 版本及可读取的 DCStorage、DCUpgrade 版本和 Enclave ID |
| `dc peerinfo` | 查看本机存储节点身份 |
| `dc memusage` | 查看本机 DCStorage 报告的内存使用情况 |
| `sudo tail -F /opt/dcnetio/log` | 跟踪管理器的依赖检查、升级决策和错误 |
| `sudo journalctl -u dc.service -n 100 --no-pager` | 排查 systemd 启动或重启异常 |

### 维护与密钥

| 命令 | 影响 |
| --- | --- |
| `dc blockgc` | 向运行中的 DCStorage 发送数据块回收请求。命令返回后通过存储日志确认进度 |
| `dc rotate-keys` | 仅限运行中的验证人链节点。调用 `author_rotateKeys` 生成新的会话密钥，会改变节点密钥状态 |
| `dc pccs_api_key` | 明文显示当前 API Key。避免在录屏、共享终端或工单中展示 |
| `sudo /usr/local/bin/dc pccs_api_key "<新密钥>"` | 更新配置中的 PCCS 密钥。随后重启 `dc.service`。已创建的 PCCS 容器仍可能使用旧环境变量 |
| `dc upgrade daemon` | `dc.service` 使用的后台入口。日常通过 systemd 管理，无需手工重复启动 |

## 下载与校验

`dc get` 先通过 DCChain 查询 CID 对应的存储节点，再从 DC 网络下载文件或目录。请使用已同步的链节点，并选择新的保存路径，**下载会覆盖同名文件**。

```bash
dc get "<CID>" --name ./report.pdf --timeout 600
dc checksum ./report.pdf
```

将输出的 SHA-256 与文件提供方公布的校验值逐字比较。`dc checksum` 也可一次接收多个本地文件路径。

| 下载参数 | 含义 |
| --- | --- |
| `--name` | 保存路径，默认使用 CID |
| `--timeout` | 下载超时秒数，默认 `600`，`0` 表示不限制下载时间 |
| `--secret` | 解密文件所需的 Base32 密钥，按需提供 |

命令行参数可能出现在 shell 历史和进程列表中。请保护下载密钥和 PCCS API Key，分享日志或截图前先脱敏。

## 配置与数据

| 主机路径或资源 | 内容 |
| --- | --- |
| [`/opt/dcnetio/etc/manage_config.yaml`](install/etc/manage_config.yaml) | 管理器配置，包括链角色、RPC 地址、镜像、PCCS 密钥和升级目标 |
| [`/opt/dcnetio/etc/dcstorage_config.yaml`](install/etc/dcstorage_config.yaml) | 存储路径、节点地址、链连接、TEE 和 Badger 设置 |
| `/opt/dcnetio/chaindata` | DCChain 本地链数据 |
| `/opt/dcnetio/disks` | 存储数据，包含 `ipfslite` 数据库 |
| `/opt/dcnetio/data` | 主机上的启停状态、进程记录、停机恢复记录和生命周期锁 |
| Docker 卷 `dcstorage` | 挂载到 **容器内** 的 `/opt/dcnetio/data`。备份时需与主机同名目录分开考虑 |

**修改管理器配置后执行 `sudo systemctl restart dc.service`。** 守护进程启动时读取配置。若磁盘配置发生变化、缺失或无法解析，自动切换会中止。修改存储配置时，在维护窗口先停存储，修改后再启动并检查日志。

- 管理器的**链连接**参数 `chainWsUrl` 与存储端 `addrs.chainUrl` 默认为 `ws://127.0.0.1:9944`。变更链地址时要分别检查这两项。`chainExposeFlag: enable` 会启用不安全的外部 RPC 和宽松的跨域访问，请勿直接暴露到公网。
- **运行模式**默认由硬件决定。SGX2 主机使用 TEE，其余主机使用原生程序。非 SGX2 主机上，若 `teeFlag: true`，仍需可访问的报告代理，默认地址为 `127.0.0.1:8886`。
- 配置**报告代理**时，省略 `teeReportServerImage` 会沿用 `ghcr.io/dcnetio/dcteereportserver:0.1.2`。显式设为 `""` 时，安装和存储维护跳过该镜像与服务，已运行的代理保持原状。

## 自动升级

### 确认升级是否生效

若最近一次存储操作是启动，`dc.service` 启动时会立即检查 **DCStorage** 版本，随后每 5 分钟评估一次升级条件。TEE 节点会随机错开检查时间。用 `dc stop storage` 停机后，即使重启管理器，存储也会保持停止状态。

1. 用 `sudo tail -F /opt/dcnetio/log` 查看 `current`、`target` 和 `source`，确认当前版本、目标版本及来源。
2. 观察 `dcstorage upgrade success`、跳过原因或失败信息。升级助手运行时可用 `dc log upgrade 100` 查看密钥交接。
3. 用 `dc uniqueid` 核对实际运行版本，再用 `dc peerinfo` 确认存储接口恢复响应。

默认目标来自链上推荐。`newVersion` 只有在版本高于链上推荐且 `enclaveId` 通过链上验证时才优先。目标必须比当前版本新，TEE 实例的 Enclave ID 已匹配时会跳过。`nodeImage` 决定启动镜像，单独修改该字段不会发起升级。

管理器先准备镜像、配置和依赖，再请求旧节点完成在途写入。**当前版本对已确认的升级停机最多等待 2 分钟，超时后可能强制替换原容器，未提交的写入可能中断。** 缺少停机接口且符合兼容条件的旧版节点采用另一套停止流程。详见[升级停机、超时与恢复](docs/dcstorage-shutdown.zh-CN.md)。

<details>
<summary>检查周期、并发控制与恢复边界</summary>

- 每个守护进程同时只执行一次升级检查。冷启动时本机 `/version` 暂不可用，会每 10 秒重试一次，最长约 2 分钟。链 RPC 单次超时 10 秒，等待链同步最多 1 分钟。
- TEE 节点检查成功后，按链上在线节点数随机延后下次检查。0–20 个节点的上限为 1 小时，21–100 个为 6 小时，更多节点或无法读取数量时为 24 小时。原生模式按常规周期运行。批量重启管理器仍可能触发集中检查。
- 镜像拉取或导入的单次时限为 1 小时。管理器检查 Docker 返回的数据流和本机镜像。下载、等待密钥交接和轮询停机进度期间会释放生命周期锁。
- 启停、依赖恢复和升级切换共用 `.lifecycle.lock`。手动启停会更新 `.cmdstate.generation` 与 `.cmdstate`，先停再启会使旧升级任务失效。请保留锁文件和 `.cmdstate.shutdown` 恢复记录。外部 Docker 操作不受这把锁约束。
- 镜像切换时保留数据卷。若新配置发布失败且原配置仍匹配，管理器尝试恢复原镜像。一旦尝试启动新版本，数据库格式可能已经变化，管理器不会自动降级。

</details>

<a id="manage-badger-service"></a>

## 独立运行 Badger Service

默认由 DCStorage 直接打开数据库。若希望在 DCStorage 升级期间保持数据库进程运行，可以启用独立的 Badger Service。两个进程通过同机 Unix socket 通信，**任何时候都只能有一个进程打开 `ipfslite` 数据库**。

### 首次迁移

1. 在维护窗口运行 `dc stop storage`，确认存储已停止。备份两份配置并制作数据库快照，先用快照验证接管流程和服务身份。
2. 将下列字段合并到对应文件。两份配置的开关和模式要一致。请将示例中的占位符换成已验证的固定标签，也可用 `镜像名@sha256:摘要` 指定镜像。提前用 `docker pull` 拉取该镜像。安装脚本会拒绝使用 `latest` 标签的 Badger 镜像。

```yaml
# /opt/dcnetio/etc/manage_config.yaml
badgerServiceEnabled: true
badgerServiceImage: "ghcr.io/dcnetio/badger-service:<已验证的标签>"
badgerServiceMode: auto
```

```yaml
# /opt/dcnetio/etc/dcstorage_config.yaml
dbrestore: false
badgerService:
  enabled: true
  mode: auto
  socket: /run/dcnetio/badger-service.sock
  ipfslitePath: /opt/dcnetio/disks/ipfslite
```

3. 在安装包解压目录执行 `bash scripts/repair-badger-dir.sh --check`，检查运行目录和开机规则。只替换过 `dc` 的节点请参照[批量排查和修复](docs/badger-service-upgrade.zh-CN.md#批量排查和修复)。切换挂载方式后，旧的 DCStorage 容器可能需要重建。若出现 `configuration drift`，按下方排查表处理。
4. 运行 `sudo systemctl restart dc.service`，再执行 `dc start storage`。管理器先启动 Badger，最多等待 30 秒确认 socket 可连接，再启动 DCStorage。首次迁移请按此顺序统一启动。
5. 通过 `dc status badger` 和 `dc log storage 100` 确认服务可连接且存储完成初始化。仅 socket 开始监听时，数据库可能仍未打开。

`auto` 在 SGX2 主机选择 `tee`，其余选择 `native`。TEE 模式通过双向本地证明后交接数据库密钥。原生模式依赖同机 socket 权限控制访问，不应跨主机或通过 TCP 转发。两种模式共用一个镜像，需要同时提供 `badger-service` 和 `badger-service_native` 入口。管理器不会自动升级该镜像。

启用后，守护进程每 10 秒检查 Badger 容器身份、启动时间和 socket。若实例变化，会重启 DCStorage 建立新会话。回退前先执行 `dc stop badger`，确认两个服务均已停止，再恢复两份配置并检查数据库兼容性。目录或权限异常见 [Badger Service 运行目录修复指南](docs/badger-service-upgrade.zh-CN.md)。

## 故障排查

| 现象 | 优先检查 |
| --- | --- |
| `dc` 打开了系统计算器，或执行了错误的程序 | 用 `type -a dc` 检查路径。项目命令位于 `/usr/local/bin/dc`，系统 `/usr/bin/dc` 保留 |
| 无法读取配置、访问 Docker 或连接 socket | 用 `id -nG` 确认已加入 `docker`、`dcnetio`，重新登录后再试。写入管理器配置需要所有者权限 |
| `dc status` 显示运行，但 `dc peerinfo` 失败 | 查看 `dc log storage 100`、`dc log chain 50` 和管理器日志，确认链同步、PCCS 与存储初始化进度 |
| `configuration drift` | 对照报错核对镜像、挂载与启动参数。备份后先停存储，涉及 Badger 时用 `dc stop badger`。确认目标容器已停止后仅移除需重建的容器，保留数据卷，再执行 `dc start storage` |
| `/run/dcnetio` 缺失 | 在解压目录运行 `sudo bash scripts/repair-badger-dir.sh`，按[修复指南](docs/badger-service-upgrade.zh-CN.md)检查宿主机目录和 socket 权限 |
| 修改配置后自动维护中止 | 检查两份 YAML，执行 `sudo systemctl restart dc.service`，再看 `sudo systemctl status dc.service` 和管理器日志 |

## 更新或卸载 DCManager

**更新管理器**时，在新版部署包的解压目录重新执行 `sudo ./install.sh`。安装器使用独立的 APT 源列表，默认保留原配置和镜像引用，按原引用拉取镜像。已有配置不会因 `--registry cn` 自动切换镜像仓库。

仅在明确需要恢复随包默认配置时使用 `--overwrite-config`。安装器会先备份到 `/opt/dcnetio/config-backup.*`。如果安装在停止守护进程后失败，请修复报错并重新运行安装脚本，确认 `dc.service` 已恢复。

**卸载管理器**会停止服务并移除受管容器、命令和 systemd 单元，保留配置、节点数据、Docker 卷和镜像。请在维护窗口执行。

```bash
sudo /opt/dcnetio/bin/uninstall.sh
```

## 从源码构建

CI 和发布流程使用 [go.mod](go.mod) 声明的 Go 补丁版本。运行 `go env GOVERSION` 可核对本机实际使用的版本。在仓库根目录执行发布检查，并将 Linux AMD64 可执行文件输出到 `dist`。

```bash
bash install/scripts/tests/safety_test.sh
bash install/scripts/tests/install_test.sh
go mod tidy -diff
go mod verify
go test -mod=readonly ./...
go vet -mod=readonly ./...
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -trimpath -ldflags="-s -w" -o dist/dc ./dc
```

`dist/dc` 是单个可执行文件。完整安装包还包含安装脚本、配置模板和 systemd 单元，打包流程见 [release.yml](.github/workflows/release.yml)。安装脚本测试使用临时目录和模拟命令，详见[测试说明](install/scripts/tests/README.md)。

## 许可证

[MIT](LICENSE)
