# DC

**DC** (Decentralized Cloud) is a versatile decentralized cloud service known as Depin. It empowers traditional developers to create Web3.0 applications with the same ease as developing conventional internet applications. Simultaneously, it removes the hurdles for traditional internet users, allowing them to navigate Web3.0 applications as effortlessly as they would with conventional ones. This approach enables users to smoothly transition into the Web3.0 realm before diving into its specialized knowledge.  
The **DC**  network is structured around both core and auxiliary components. The core component is made up of the cloud service node, DCStorage, and the blockchain, DCChain. On the other hand, the auxiliary component encompasses a variety of tools and programs: DCUpgrade, which assists in updating DCStorage; DCManager, a management tool for DC nodes; DappSDK, which is offered to DApp developers; and DC_Debugenv, a local debugging environment for DApps, among others.  

- **DCChain**: DCChain is a public blockchain developed  based on Substrate, with its core functions concentrated in a pallet called DCNode, which serves as the incentive layer and consensus layer of the DC network. It is responsible for maintaining the consensus data across the entire network, including subscription information for user cloud service spaces, binding relationships between user accounts, associations between users and files/databases/NftAccounts, storage locations of files and databases, basic information of cloud service nodes, and reward information for various participating parties.
  
- **DCStorage**: Nodes running DCStorage within the DC network are called cloud service nodes. They operate on Intel SGX Enclaves as Trusted Execution Environments (TEEs), providing web3.0 applications with capabilities similar to traditional cloud services, including file storage, database management and access, inter-user communication routing, user message data caching, and submission of consensus-requiring data to the blockchain. Web3.0 applications built on DC can directly invoke the decentralized capabilities offered by DCStorage via the gRPC protocol, thus achieving high performance and concurrency at scale - application experiences not possible in the original blockchain smart contract model.
- **DAppSDK**:A complete set of gRPC interfaces and client SDKs are provided, allowing developers to create web3.0 applications as if they were developing web2.0 applications, without the need to understand blockchain technology. Developers can simply refer to the interfaces provided by DC for rapid development of web3.0 applications.
- **DC_DebugEnv**: Deployed based on Docker, the entire DC test network can be set up locally for development and debugging. Once the DApp development is complete, it only requires switching the blockchain address to the official DC network to go live and launch.
- **DCManager**: The DC network node deployment and maintenance tools assist users in quickly setting up and operating DC network nodes, and provide monitoring and maintenance functions for the nodes.
- **DCUpgrade**: The DC network node upgrade tool is mainly responsible for assisting in the transition and transfer of keys sealed by TEE during the DCStorage upgrade process. The program itself also runs in a TEE.
- **Badger Service**: An optional dedicated EGo container that exclusively opens the existing encrypted `/opt/dcnetio/disks/ipfslite` datastore. DCStorage and Badger Service communicate through `/run/dcnetio/badger-service.sock`; the database remains closed until DCStorage completes mutual local attestation and provisions the existing engine key.

## Preparation work

- Hardware requirements:
  
  CPU must support SGX 2.0 and EPC size must be greater than or equal to 64G, also ensure that SGX feature is enabled in the BIOS.  
  Intel's third-generation (Ice Lake) Xeon Scalable processors, as well as the majority of the fourth-generation (Sapphire Rapids) Xeon Scalable processors,including the Silver, Gold, and Platinum tiers support SGX 2.0 and EPC size is greater than or equal to 64G.

- Operating system requirements:

  Ubuntu 22.04
  
- Other configurations

  - **Secure Boot** in BIOS needs to be turned off
  - If need to run DCStorage,you should register with [Intel](https://api.portal.trustedservices.intel.com/provisioning-certification)(Click on 'Subscribe' in the page) to get a PCCS API key.This key will be used to config to **DC** service.

## Install dependencies

### Install **DC** service

```shell
sudo ./install.sh # Use 'sudo ./install.sh --registry cn' to accelerate installation in china 
. /etc/bash_completion # to enable command completion
```

The installer requires Ubuntu amd64. It uses its own APT source list at
`/opt/dcnetio/etc/install-apt.list`; existing system and third-party repositories
are not rewritten or queried by the installer. `--registry cn` selects the Aliyun
Ubuntu and Docker mirrors for installation. No full-system upgrade is performed.
A failing unrelated NodeSource repository therefore does not block installation,
but still needs separate repair for normal system-wide APT operations.

Rerunning the installer keeps existing configuration and pulls its exact image
references without changing their versions or registry. On a fresh install,
`--registry` also selects the DC image registry. To explicitly replace existing
configuration with the bundled defaults, run:

```bash
sudo ./install.sh --registry cn --overwrite-config
```

Existing configuration is backed up under `/opt/dcnetio/config-backup.*` before
replacement. The command is linked at `/usr/local/bin/dc`, leaving the system
`/usr/bin/dc` untouched. Existing local regular files are backed up before linking. Package,
image-pull and service-start failures stop installation with a nonzero status.
Docker installed through Snap must be migrated manually before installation.

Set `teeReportServerImage: ""` in `manage_config.yaml` to skip pulling the
report image and managing the report container during storage startup and
automatic upgrades. An existing report container keeps its current state.
If the field is omitted, DCManager retains the legacy default
`ghcr.io/dcnetio/dcteereportserver:0.1.2`. A nonempty value selects the exact
image for hosts without SGX2. On those hosts, DCStorage with `teeFlag: true`
still needs a reachable report agent (default `127.0.0.1:8886`).
Badger Service retains its explicit
configured pin and is never upgraded implicitly.

Reinstallation stops the maintenance daemon, serializes configuration replacement
with storage lifecycle operations, snapshots configuration, and restarts the new
manager after preparation succeeds. If installation fails after the daemon stops,
it stays stopped: fix the error and rerun before resuming automatic maintenance.
Stored data permissions are not recursively changed.

Uninstallation stops the daemon and managed containers, then removes the CLI and
systemd unit. Configuration, node data, Docker volumes and images are retained for
recovery or reinstallation. Permanent data deletion is a separate manual operation.

### Config service

- Config service
  
    ```shell
    dc config
    ```

  First select the boot mode according to the prompt, there are mainly two modes: validator mode and normal node mode; Next, configure the PCCS API key subscribed from the [Intel website](https://api.portal.trustedservices.intel.com/provisioning-certification)  according to the prompts (if not configured separately).

- Check PCCS API key
  
  ```shell
  dc pccs_api_key
  ```

- Config PCCS API key separately

  ```shell
  dc pccs_api_key <pccs_api_key>
  ```

  pccs_api_key is the key you get from Intel

### Run service

Storage start/stop, Badger reconciliation, and upgrade Docker transitions share
the host file lock `/opt/dcnetio/data/.lifecycle.lock`. Do not unlink this file
while managers are running. Explicit storage start/stop records `.cmdstate`
under this lock before changing containers. Each explicit command first writes
a unique random revision by atomic rename to `.cmdstate.generation`; a revision
write failure aborts the command before changing state or containers. The
`.cmdstate` contents remain `start` or `stop`. Automatic transitions re-read it
after acquiring the lock, so a completed stop prevents a pending upgrade or
reconciliation from restarting storage. Internal `Locked` helpers require the
caller to own the lock; they do not acquire it again. Upgrade preparation
captures the revision before taking the transition lock and every upgrade
transition must still match it. A stop followed by start invalidates an older
upgrade. Automatic reconciliation does not change the revision. The manager
configuration is a startup snapshot: after editing `manage_config.yaml`, restart
dcmanager before starting storage or allowing automatic reconciliation or an
upgrade to continue. Those transitions compare the persisted structured config
with the startup snapshot while holding the lifecycle lock and fail closed if
the file changed, is missing, or cannot be parsed. Existing
installations without a revision file remain supported until an explicit command
creates one; unreadable or malformed revisions fail closed.

Image downloads and upgrade key-transfer waits run outside the lock. The final
node replacement checks the image locally before stopping storage and leaves a
healthy Badger Service running. Docker recreation also checks the replacement
image locally before removing an existing container; it does not pull images.

After editing `/opt/dcnetio/etc/manage_config.yaml`, run
`sudo systemctl restart dc.service`. When storage is marked `start`, the daemon
immediately checks for a dcstorage upgrade and keeps its five-minute schedule.
If the local version endpoint is still starting, it retries that read every ten
seconds for about two minutes. A manual stop remains in effect.

A manual target in `newVersion` takes precedence only if its version exceeds
the chain recommendation and its enclave ID can be verified on chain.
An unapproved ID leaves the chain recommendation in effect. If the allowlist
cannot be read, the check fails and retries on a later tick. Chain RPCs use a
ten-second timeout per call. A sync wait ends after one minute.
The target must be newer than
the running version. A matching TEE enclave also skips replacement.
`nodeImage` is the startup image. Changing it alone does not request an upgrade.

Follow `sudo tail -F /opt/dcnetio/log` for the current version, target and
source, then look for `dcstorage upgrade success`, a skip reason or a failure.
Check the running version with `dc uniqueid`. Restarting the manager alone
does not confirm a successful storage upgrade.

The manager checks Docker's streamed pull and import responses for errors,
including errors reported after HTTP 200. Each pull or import has a one-hour
deadline. Before changing containers it checks the local image and validates
the Badger configuration, then repeats those checks before stopping storage.

The daemon runs at most one upgrade worker at a time and receives its result on
a one-slot buffered channel. Downloads and key-transfer waits leave the main
select available for dependency supervision and quit signals. The main loop
sets the randomized SGX2 cooldown when it receives a successful result, after
checking that the captured revision still matches the current started intent.
For TEE nodes the worker reads `DcNode.OnchainPeerNumber` after a successful
check. The random delay ranges from zero to under one hour for 0–20 nodes,
six hours for 21–100, or 24 hours for larger networks. Missing or invalid
counts and RPC failures (including a five-second timeout) use the 24-hour
limit. The next five-minute tick at or after the deadline can run the check.
A new explicit storage start invalidates the old cooldown. Native mode keeps
the regular schedule. A successful replacement re-executes the manager with
the same PID. Every daemon startup checks immediately, so a simultaneous
fleet restart can still trigger simultaneous upgrades.

On quit the daemon exits the process without waiting for the worker.
Downloads are not cancelled and the buffered result does not require a receiver.
Lock acquisition and some Docker lifecycle requests have no overall deadline, so a hung Docker
daemon can still delay stop and supervision during locked transitions. These
are cooperative locks: external Docker commands, old managers, and installer
scripts do not participate. The lock does not provide rollback after a failed
replacement or serialize preparations across different daemon processes.

- Please make sure the following ports are not occupied before starting：
  - 60666 9944   (for DCChain)
  - 6667 4006 4016 4026(for DCStorage)
  - 6666  (for DCUpgrade)
  - 8081  (for PCCS)

- View command help information
  
  ```shell
  dc help
  ```

- Start Service

  ```shell
  dc start {storage|badger|chain|pccs|all}
  ```

- Check service status

  ```shell
  dc status
  ```

- View service log

  ```shell
  dc log {storage|badger|chain|upgrade|pccs} [num]
  ```

- View service version information, and the current node's EnclaveID for DCStorage

  ```shell
  dc uniqueid
  ```

- View the node information of the current network

  ```shell
  dc peerinfo
  ```

- Stop service

  ```shell
  dc stop {storage|badger|chain|pccs|all}
  ```

### Manage Badger Service

[中文升级指南：修复 `/run/dcnetio` 缺失并设置开机自动创建](docs/badger-service-upgrade.zh-CN.md)

Badger Service support is backward compatible and disabled by default. Enable it in both configuration files after validating the service enclave identity and testing datastore takeover on a production snapshot:

```yaml
# /opt/dcnetio/etc/manage_config.yaml
badgerServiceEnabled: true
badgerServiceImage: ghcr.io/dcnetio/badger-service:<validated-tag>
badgerServiceMode: auto
```

The default `auto` selects TEE on SGX2 hosts and native otherwise for both processes. Both configuration files must use matching modes (`auto`, `tee`, or `native`); omitted modes mean `auto`. Native containers receive the shared disks and `/run/dcnetio` socket mount but no SGX devices; Unix socket permissions are the authentication boundary, so this mode must not be used across hosts or over TCP. Explicit native mode also skips TEE key-transfer helpers during node upgrades on SGX2 hosts. TEE mode performs mutual local attestation before provisioning the database key. All modes use the single pinned `badgerServiceImage`; the installer pulls it once and never substitutes `latest` or rewrites image references. The obsolete `badgerServiceNativeImage` setting is no longer used.

```yaml
# /opt/dcnetio/etc/dcstorage_config.yaml
dbrestore: false
badgerService:
  enabled: true
  mode: auto
  socket: /run/dcnetio/badger-service.sock
  ipfslitePath: /opt/dcnetio/disks/ipfslite
```

The single image must contain both entrypoints: `badger-service` is the `ego bundle` executable and is invoked directly; `badger-service_native` runs the ordinary Go artifact. DCManager explicitly selects the entrypoint. Both accept these command arguments; native mode additionally receives `-native`:

```text
-socket /run/dcnetio/badger-service.sock
-ipfslite /opt/dcnetio/disks/ipfslite
```

`dc start storage` prepares dependencies, starts Badger Service and waits up to 30 seconds for its UDS listener before starting DCStorage. The instance is checked before and after node startup and recorded only if unchanged. The service does not need the database key to listen; DCStorage sends the compatible engine key in an encrypted provisioning handshake. TEE mode additionally requires mutual local attestation; native mode relies on restricted same-host socket access. A configuration mismatch or missing socket prevents DCStorage startup. Normal node upgrades keep the healthy Badger Service running. The installer provisions /run/dcnetio through systemd-tmpfiles at install and boot (root:dcnetio, mode 2710). The root-owned service creates a 0660 socket with the inherited dcnetio group. The group can connect and only root can replace directory entries. An existing older 0600 socket requires an explicit permission migration or a service maintenance restart with the updated image.

`dc stop storage` stops DCStorage and its upgrade helper. Badger Service keeps the datastore open, so the next `dc start storage` can reconnect to the same service. Both `dc stop badger` and `dc stop all` stop DCStorage before stopping Badger Service. `dc status all` and `dc log badger` include the managed service.

DCManager never replaces a running DCStorage or Badger Service container when its image, command, mounts, devices, network, or restart policy has drifted. Stop DCStorage first, stop and remove the drifted container, then run `dc start storage` to recreate the stack. This explicit workflow prevents a same-image Badger Service specification change from replacing the database process while DCStorage still has an active session.

For the first migration, do not start the containers separately. Stop DCStorage, take and verify a datastore snapshot, update both configuration files, pull the validated Badger Service image, and run `dc start storage`. DCManager will start Badger Service first and start DCStorage only after the UDS listener is reachable. Keep `dbrestore: false`; test the procedure against the snapshot before pointing Badger Service at the production datastore. Roll back by stopping both containers and restoring the two configuration files—never let legacy DCStorage and Badger Service open `ipfslite` at the same time.

The upgrade daemon checks the Badger Service container ID, Docker `StartedAt` value, and live UDS listener every 10 seconds. If Docker restarts or replaces the service, DCManager stops and restarts DCStorage so it establishes a new attested session. Keep the daemon running in production; Docker's restart policy alone cannot rebuild DCStorage's attested session. The shared socket directory is mounted into both containers. In remote mode, Badger Service must be the only process that opens the `ipfslite` datastore, even though DCStorage still mounts the parent disks directory for its other data.

### Uninstall service
  
  ```shell
  cd /opt/dcnetio/bin
  sudo ./uninstall.sh
  ```

## License

[MIT](LICENSE)
