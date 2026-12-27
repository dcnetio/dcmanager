# DCManager

DCManager runs a DC (Decentralized Cloud) node on one Ubuntu host. The `dc` command controls Docker services and provides diagnostics and file tools. The `dc.service` systemd unit runs `dc upgrade daemon` to monitor storage dependencies and check for DCStorage upgrades.

- **DCChain** records subscriptions, account associations, storage locations and node rewards. Run it as a regular node or a validator.
- **DCStorage** provides file and database access, message routing and caching for applications using the DAppSDK and gRPC. It submits consensus data to DCChain.
- **PCCS** caches Intel SGX certification data. **DCUpgrade** helps transfer sealed node keys during TEE upgrades.
- **Badger Service** optionally keeps the database open across DCStorage replacements. It is disabled by default.

## Install on Ubuntu

Use Ubuntu 22.04 amd64 with systemd, sudo access and network access to package and image registries. Migrate Snap Docker before installation. For the project's SGX production setup, enable SGX 2.0 in the BIOS, provision at least 64 GB of EPC and disable Secure Boot. Subscribe to [Intel Provisioning Certification](https://api.portal.trustedservices.intel.com/provisioning-certification) for a PCCS API key.

Check host ports before startup. DCChain uses 60666 and 9944, DCStorage uses 6667, 4006, 4016 and 4026, DCUpgrade uses 6666 and PCCS uses 8081. Restrict access to management and RPC endpoints.

From the extracted package directory, run one installer command.

```bash
sudo ./install.sh
```

For domestic mirrors in China, use `sudo ./install.sh --registry cn` instead. The installer uses its own APT source list, installs dependencies, pulls images and sets up `/usr/local/bin/dc`. Sign out and back in to refresh your `docker` and `dcnetio` group memberships. Use `type -a dc` if the shell resolves the system calculator at `/usr/bin/dc`.

## First startup

**Only initialize a fresh node.** Confirming a second `dc config` removes the chain container and deletes local chain data under `/opt/dcnetio/chaindata`. Use `dc start chain` or `dc start all` to resume an existing node.

1. Run `sudo /usr/local/bin/dc config` to write the protected configuration. Choose `n` for a regular node or `y` for a validator. Enter the PCCS API key when prompted.
2. The CLI starts DCChain and follows its logs. Press Ctrl+C to leave the log view. Run `sudo systemctl restart dc.service` to load the configuration.
3. Check `dc status chain` and `dc log chain 50`. For a chain-only node, stop here.
4. Once the chain has synced, run `dc start storage`. The manager prepares PCCS and any enabled dependencies. Press Ctrl+C to leave the logs.
5. Run `dc status`, `dc uniqueid` and `dc peerinfo`. Confirm that the daemon, chain, storage and PCCS are running and that the local storage node returns a version and Peer ID. A disabled Badger Service shows as stopped.

## Daily operations

| Task | Command and behavior |
| --- | --- |
| Show CLI help, version and EPC size | `dc help` |
| Start a service | `dc start storage`, `dc start chain`, `dc start pccs` or `dc start badger`. Use `dc start all` for chain followed by storage and its dependencies |
| Stop storage for maintenance | `dc stop storage` also stops the upgrade helper. A separate Badger Service keeps running |
| Stop the database | `dc stop badger` stops storage before Badger Service, then stops the upgrade helper |
| Stop other services | `dc stop chain` or `dc stop pccs`. `dc stop all` stops storage, Badger, the upgrade helper, chain and PCCS. The manager and report agent are separate |
| Check status | `dc status` defaults to `all`. Select `storage`, `chain`, `badger` or `pccs` for one service |
| Follow container logs | `dc log storage 100`. Also accepts `chain`, `badger`, `upgrade` and `pccs`. The default is 100 lines. Use 0 for logs since the current container start |
| Inspect the local node | `dc uniqueid` for versions and enclave IDs, `dc peerinfo` for identity, `dc memusage` for storage memory usage |
| Request block garbage collection | `dc blockgc` sends the request. Check storage logs for progress |
| Generate new validator session keys | `dc rotate-keys` changes keys on a running validator chain node |
| Read or update the PCCS key | `dc pccs_api_key` prints the key in plain text. `sudo /usr/local/bin/dc pccs_api_key "<key>"` updates the configuration. An existing PCCS container may retain its old environment |
| Retrieve content | `dc get "<CID>" --name ./download.bin --timeout 600` looks up storage peers on chain and downloads the file. Choose a new path to avoid overwriting an existing file |
| Verify local files | `dc checksum ./download.bin` prints SHA-256. Compare it with the expected digest |

`dc get` defaults to the CID as the output name and a 600-second download timeout. Set `--timeout 0` for unlimited download time. Pass `--secret` only when a Base32 decryption key is required. Protect secrets from shell history, process listings and shared terminal output.

## Configuration and maintenance

- Edit `/opt/dcnetio/etc/manage_config.yaml` for images, chain settings and manager options. After changes, run `sudo systemctl restart dc.service`. Review `/opt/dcnetio/etc/dcstorage_config.yaml` for storage paths, networking and TEE settings.
- On hosts without SGX2, storage with `teeFlag: true` still needs a reachable report agent, normally at `127.0.0.1:8886`. Omitting `teeReportServerImage` selects `ghcr.io/dcnetio/dcteereportserver:0.1.2`. An explicit empty string skips management of the report image and container.
- Use `dc stop storage` to record a planned shutdown. While storage is requested, the daemon checks at startup and evaluates the upgrade schedule every five minutes. TEE nodes may defer checks. `nodeImage` selects the startup image. A higher `newVersion` needs an enclave ID verified on chain to override the recommendation.
- Follow `sudo tail -F /opt/dcnetio/log` for upgrade decisions. After a confirmed managed shutdown, the manager may force replacement of the original container at the two-minute deadline. Pending writes can be interrupted. Verify the actual version with `dc uniqueid`.
- For a first Badger migration, stop storage, snapshot and test the datastore, and configure both YAML files with matching enable flags and modes. Pull a validated, pinned image before starting. Never let two processes open `/opt/dcnetio/disks/ipfslite`. Follow the [migration guide](https://github.com/dcnetio/dcmanager#manage-badger-service). If `/run/dcnetio` is missing, run `sudo bash scripts/repair-badger-dir.sh` from the package directory.

## Update or uninstall DCManager

Rerun the new installer to preserve the current configuration and pull its exact image references. Use `--overwrite-config` only to restore bundled defaults. The installer takes a snapshot under `/opt/dcnetio/config-backup.*`. If installation fails after stopping the daemon, fix the error and rerun the installer.

To uninstall, run `sudo /opt/dcnetio/bin/uninstall.sh` in a maintenance window. The uninstaller stops and removes managed containers, the CLI and the systemd unit. It keeps configuration, node data, Docker volumes and images.

[Project documentation](https://github.com/dcnetio/dcmanager) · [MIT license](LICENSE)
