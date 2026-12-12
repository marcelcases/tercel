#!/bin/sh
# Required release values are injected into the immutable installer artifact.
set -eu
umask 077

: "${TERCEL_VERSION:?TERCEL_VERSION is required}"
: "${TERCEL_SHA256_AMD64:?TERCEL_SHA256_AMD64 is required}"
: "${TERCEL_SHA256_ARM64:?TERCEL_SHA256_ARM64 is required}"
: "${TERCEL_SERVICE_URL:?TERCEL_SERVICE_URL is required}"

if [ -t 1 ]; then
  accent=$(printf '\033[1;38;2;232;138;69m'); reset=$(printf '\033[0m')
else
  accent= reset=
fi
heading() { printf '\n%s╭─%s\n%s|  Tercel%s\n%s|  One hop to your shell.%s\n%s╰─%s\n' "$accent" "$reset" "$accent" "$reset" "$accent" "$reset" "$accent" "$reset"; }
step() { printf '%s›%s %s\n' "$accent" "$reset" "$1"; }
success() { printf '%s✓%s %s\n' "$accent" "$reset" "$1"; }

case "$(uname -s)" in Linux) ;; *) echo "Tercel supports Linux only" >&2; exit 1;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64; checksum=$TERCEL_SHA256_AMD64;; aarch64|arm64) arch=arm64; checksum=$TERCEL_SHA256_ARM64;; *) echo "Unsupported architecture: $(uname -m)" >&2; exit 1;; esac

home=${TERCEL_HOME:-${HOME:?HOME is required}/.tercel}
bin_dir=$home/bin
local_bin=$HOME/.local/bin
mkdir -p "$bin_dir" "$home/run" "$home/tmp" "$local_bin"
chmod 700 "$home" "$bin_dir" "$home/run" "$home/tmp" "$local_bin"
if [ ! -f "$home/config.toml" ]; then printf 'service_url = "%s"\n' "$TERCEL_SERVICE_URL" >"$home/config.toml"; fi
chmod 600 "$home/config.toml"
managed_env='# Tercel-managed local environment.\nexport PATH="$HOME/.local/bin:$PATH"\n'
if [ ! -e "$local_bin/env" ]; then
  printf '%b' "$managed_env" >"$local_bin/env"
  chmod 600 "$local_bin/env"
fi
managed_shell='# Tercel\n. "$HOME/.local/bin/env"\nexport PATH="$HOME/.local/bin:$PATH"\n# End Tercel\n'
for profile in "$HOME/.profile" "$HOME/.bashrc"; do
  [ -f "$profile" ] || : >"$profile"
  if ! grep -Fq '. "$HOME/.local/bin/env"' "$profile" || ! grep -Fq 'export PATH="$HOME/.local/bin:$PATH"' "$profile"; then
    printf '\n%b' "$managed_shell" >>"$profile"
  fi
done

base_url=${TERCEL_RELEASE_BASE_URL:-https://github.com/marcelcases/tercel-agent/releases/download/$TERCEL_VERSION}
asset=tercel_linux_$arch
work=$(mktemp -d "$home/tmp/tercel.XXXXXX")
trap 'rm -rf "$work" "$home/tmp"' EXIT HUP INT TERM

heading
step "Downloading Tercel $TERCEL_VERSION for Linux/$arch"
if command -v curl >/dev/null 2>&1; then
  if [ -t 1 ]; then
    printf '%s' "$accent"
    COLUMNS=80 curl --fail --location --proto '=https' --tlsv1.2 --progress-bar -o "$work/tercel" "$base_url/$asset"
    printf '%s\n' "$reset"
  else
    curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 -o "$work/tercel" "$base_url/$asset"
  fi
elif command -v wget >/dev/null 2>&1; then
  wget -O "$work/tercel" "$base_url/$asset"
else
  echo "curl or wget is required" >&2
  exit 1
fi
actual=$(sha256sum "$work/tercel" 2>/dev/null | awk '{print $1}' || shasum -a 256 "$work/tercel" | awk '{print $1}')
[ "$actual" = "$checksum" ] || { echo "Tercel checksum verification failed" >&2; exit 1; }
chmod 700 "$work/tercel"
mv -f "$work/tercel" "$bin_dir/tercel"
ln -sfn "$bin_dir/tercel" "$local_bin/tercel"
success "Verified agent installed"

step "Starting the local agent"
printf '  Waiting for the local agent to start\n'
mkdir -p "$HOME/.config/systemd/user"
cat >"$HOME/.config/systemd/user/tercel.service" <<EOF
[Unit]
Description=Tercel agent
[Service]
ExecStart=$bin_dir/tercel agent
Restart=on-failure
RestartSec=2
[Install]
WantedBy=default.target
EOF

if systemctl --user daemon-reload >/dev/null 2>&1 && systemctl --user enable tercel.service >/dev/null 2>&1 && systemctl --user restart tercel.service >/dev/null 2>&1; then
  :
else
  if [ "${TERCEL_UPGRADE:-0}" = 1 ] && [ -r "$home/run/agent.pid" ]; then
    pid=$(cat "$home/run/agent.pid" 2>/dev/null || true)
    case "$pid" in
      ''|*[!0-9]*) ;;
      *)
        if [ -r "/proc/$pid/cmdline" ] && tr '\000' ' ' <"/proc/$pid/cmdline" | grep -Fq "$bin_dir/tercel"; then
          kill "$pid" 2>/dev/null || true
          attempt=0
          while kill -0 "$pid" 2>/dev/null; do
            attempt=$((attempt + 1))
            [ "$attempt" -ge 40 ] && { kill -KILL "$pid" 2>/dev/null || true; break; }
            sleep 0.05
          done
        fi
        ;;
    esac
  fi
  nohup "$bin_dir/tercel" agent >"$home/agent.log" 2>&1 &
fi
attempt=0
while :; do
  status=$("$bin_dir/tercel" status 2>/dev/null || true)
  [ -n "$status" ] && break
  attempt=$((attempt + 1))
  if [ "$attempt" -ge 35 ]; then
    echo "Tercel agent did not start within 35 seconds" >&2
    [ -s "$home/agent.log" ] && tail -n 20 "$home/agent.log" >&2 || true
    exit 1
  fi
  sleep 1
done
success "Agent process started"

if [ "${TERCEL_UPGRADE:-0}" = 1 ]; then
  case "$status" in
    *"is up."*) success "Existing pairing preserved.";;
    *) success "Agent upgraded. Run tercel pair when you are ready to link this host.";;
  esac
else
  case "$status" in
    *"is up."*) success "This host is already linked.";;
    *) "$bin_dir/tercel" pair --wait;;
  esac
fi

printf '\n%sTercel is ready.%s\n\n' "$accent" "$reset"
printf 'Go to %shttps://te.rcel.xyz%s and open a new shell.\n\n' "$accent" "$reset"
printf 'Optional: keep the agent running after logout with:\n  sudo loginctl enable-linger %s\n\n' "$(id -un)"
printf 'To upgrade agent, run: %stercel upgrade%s\n' "$accent" "$reset"
printf 'To revoke passkey, run: %stercel revoke%s\n' "$accent" "$reset"
printf 'To uninstall, run: %stercel uninstall%s\n\n' "$accent" "$reset"
