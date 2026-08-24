# Hopty agent

The public Linux agent for Hopty browser terminals.

- Go single binary for Linux amd64 and arm64.
- Runs as the local Unix user; never requires permanent privilege.
- Public protocol: [`docs/protocol-v1.md`](docs/protocol-v1.md).

## Development

Only Docker and Docker Compose are required on the host.

```sh
make test
make build
make dev
```

## Release versions

Published agent tags use the stable Semantic Versioning 2.0.0 form `vMAJOR.MINOR.PATCH`; prerelease suffixes such as `-alpha` and `-beta` are not published. Compatible fixes increment the patch component, while new backward-compatible features increment the minor component.

## Installation

The immutable service installer injects a release version, SHA-256 digest, and service origin before it is served as `/install.sh`. It installs under `~/.hopty/`, verifies the binary, starts a user service when available, then runs `hopty pair`. It never invokes `sudo`; it only prints the optional `loginctl enable-linger` command. During pairing, the agent supplies its local Unix username and hostname on its authenticated control connection so the newly created passkey is labelled `user@hostname`.

The service Pages build resolves the latest published release from GitHub metadata, so agent version/checksum values are not Pages settings. `hopty upgrade` reads that immutable installer metadata, verifies the matching binary checksum, replaces the local binary atomically, and restarts the agent without changing its identity or pairing. The release workflow optionally refreshes the staging Pages build when the `HOPTY_PAGES_STAGING_DEPLOY_HOOK` GitHub secret is configured; it is disabled by default.

Useful local commands:

```text
hopty pair        # create a pairing link and wait for browser confirmation
hopty status      # installed, paired, or active-session status
hopty upgrade     # download and install the latest verified agent release
hopty revoke       # revoke the passkey and close active sessions
hopty uninstall    # revoke, stop the user service, and remove agent files
```

The installer sources `~/.local/bin/env` and adds `~/.local/bin` to both `.profile` and `.bashrc`. Uninstall removes only the installer-managed block and environment file.

`hopty agent` is the foreground daemon entry point used by the generated systemd user service (or the installer fallback). It maintains the local control socket and hosted control connection; users normally do not run it directly.

Direct WebRTC uses agent UDP ports `55000-55099`. Hosts with a default-deny firewall must allow that inbound range at both host and provider firewalls to avoid TURN relay fallback. Terminal traffic remains DTLS-encrypted. No firewall change is needed when relayed operation is acceptable.
