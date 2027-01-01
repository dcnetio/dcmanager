# Script Safety Checks

Run from the repository root:

```bash
bash -n install/scripts/init.sh
bash -n install/scripts/uninstall.sh
bash install/scripts/tests/safety_test.sh
bash install/scripts/tests/install_test.sh
```

The checks source `init.sh`, which contains definitions only. They extract only
the shutdown function above `set -e -o pipefail` from `uninstall.sh`; they never
execute its uninstall entry point. Docker, systemctl and the dc CLI are Bash
function mocks. Fixtures and logs live in a temporary directory. No production
installation, Docker daemon access, service changes or uninstall removals occur.

Badger Service remains disabled when `badgerServiceEnabled` is absent or false.
When enabled, `badgerServiceImage` must contain an explicit non-latest tag or a
full SHA-256 digest. Both regional installers pull that exact reference and
leave its registry, tag/digest and configuration text unchanged. Parsing accepts
anchored simple scalar keys, optional single/double quotes, and trailing comments;
duplicate keys, empty values and unsupported syntax fail rather than guess.
This is deliberately not a general YAML parser or a registry lookup.

Tests cover disabled defaults, scalar parsing failures, tag/digest preservation,
pull failure, shared regional helper calls, shutdown ordering, absent containers,
and systemctl/CLI/Docker failures including containers still running. The uninstall
shutdown gate checks exact managed container names before any destructive cleanup.
Cleanup uses non-forced container removal, removes the installed unit at
`/etc/systemd/system/dc.service`, and reloads systemd. Uninstall keeps installed configuration, node data, Docker volumes and images;
only the managed containers, command files and service unit are removed.

Installer regression checks also cover regional Ubuntu sources (without proposed
or source-package repositories), isolated APT arguments, numeric tag ordering,
preservation of `v` prefixes, rejection of malformed fallback responses, exact
configured image pulls, invalid-image rejection before pulls, and CLI help/error
handling. Network and package commands are mocked; these tests do not install
packages or alter the host's repository files.

The installer defaults to keeping existing configuration and image references.
`--overwrite-config` explicitly replaces them after creating a backup. Optional
needrestart configuration is skipped when absent, existing command symlinks are
updated in `/usr/local/bin`, leaving the system `/usr/bin/dc` untouched.

These checks do not prove behavior against a live Docker daemon or systemd host.
Do not run `uninstall.sh` as a test: its entry point removes installed resources.
`install_test.sh` redirects host paths into a temporary fixture and mocks host
commands. It executes the installer entry point for fresh domestic installation,
configuration-preserving international reruns, image failure, explicit overwrite
with backup, and an unrelated existing command file. Regional image tests verify
all five pulls and unchanged configuration after a partial pull failure.

CI and release builds run both script suites and the Go maintenance tests.

The installer test also checks the repair script in an isolated fixture,
including a missing directory after reboot, read-only checks, symlink rejection
and preservation of conflicting rules before stopping the manager. On Linux
with systemd-tmpfiles installed, a temporary directory and the current user's
numeric IDs exercise real rule parsing, permissions and socket creation.
