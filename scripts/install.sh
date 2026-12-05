#!/usr/bin/env bash
# Install GoQuark from the latest GitHub Release (no local Go build required).
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/ButterFuture/GoQuark/main/scripts/install.sh | bash
#   ./scripts/install.sh
#   ./scripts/install.sh --version v1.0.0
#   ./scripts/install.sh --dir ~/.local/bin
#   ./scripts/install.sh --app        # macOS: also add GoQuark.app
#   ./scripts/install.sh --app-only   # macOS: only add GoQuark.app
#   ./scripts/install.sh --no-app     # macOS: do not ask about GoQuark.app
#   GOQUARK_INSTALL_DIR=/opt/bin ./scripts/install.sh
#
# On macOS, run from a terminal without --app / --app-only / --no-app, it asks
# whether to add GoQuark.app (default no). The answer is read from the
# terminal, so this works with `curl … | bash` too.
#
# Env:
#   GOQUARK_REPO          default ButterFuture/GoQuark
#   GOQUARK_INSTALL_DIR   default: first writable of ~/.local/bin, /usr/local/bin
#   GOQUARK_VERSION       e.g. v1.0.0 or 1.0.0 (default: latest)
#   GOQUARK_APP_DIR       where --app puts GoQuark.app (default ~/Applications)
set -euo pipefail

REPO="${GOQUARK_REPO:-ButterFuture/GoQuark}"
VERSION="${GOQUARK_VERSION:-}"
INSTALL_DIR="${GOQUARK_INSTALL_DIR:-}"
APP_DIR="${GOQUARK_APP_DIR:-${HOME}/Applications}"
BIN_NAME="goquark"
MAKE_APP=0
APP_ONLY=0
APP_CHOSEN=0

usage() {
  cat <<'EOF'
Install GoQuark from GitHub Releases.

  ./scripts/install.sh [--version vX.Y.Z] [--dir DIR] [--app | --app-only | --no-app] [--help]

  --version   Release tag (default: latest)
  --dir       Install directory (default: ~/.local/bin or /usr/local/bin)
  --app       macOS: also add GoQuark.app to ~/Applications, which opens
              `goquark tui` in Terminal from Finder, Launchpad or the Dock
  --app-only  macOS: only add GoQuark.app, for goquark already installed
              (found in --dir, then on PATH)
  --no-app    macOS: do not add GoQuark.app and do not ask
              (without any of these, a terminal run on macOS asks)
  --help      Show this help

One-liner:
  curl -fsSL https://raw.githubusercontent.com/ButterFuture/GoQuark/main/scripts/install.sh | bash
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --version|-v) VERSION="${2:-}"; shift 2 ;;
    --dir|-d) INSTALL_DIR="${2:-}"; shift 2 ;;
    --app) MAKE_APP=1; APP_CHOSEN=1; shift ;;
    --app-only) MAKE_APP=1; APP_ONLY=1; APP_CHOSEN=1; shift ;;
    --no-app) MAKE_APP=0; APP_CHOSEN=1; shift ;;
    --help|-h) usage; exit 0 ;;
    *) echo "Unknown option: $1" >&2; usage >&2; exit 1 ;;
  esac
done

need() {
  command -v "$1" >/dev/null 2>&1 || {
    echo "ERROR: required command not found: $1" >&2
    exit 1
  }
}

# make_app BIN asks BIN (goquark) to write GoQuark.app: `goquark app install`
# builds the launcher, with its icon, and records the answer in config.json so
# the TUI does not ask again. Releases before the launcher lack the command.
make_app() {
  local bin="$1"
  if [[ "$(uname -s)" != "Darwin" ]]; then
    echo "ERROR: --app is for macOS only" >&2
    exit 1
  fi
  if ! "$bin" app install --dir "$APP_DIR"; then
    echo "WARNING: could not add GoQuark.app; this goquark may predate the launcher." >&2
    echo "         Update it (goquark update), then run: goquark app install" >&2
    return 1
  fi
}

# decline_app BIN records "no" so the TUI does not ask again. Best effort.
decline_app() {
  "$1" app decline >/dev/null 2>&1 || true
}

if [[ "$APP_ONLY" == "1" ]]; then
  bin=""
  if [[ -n "$INSTALL_DIR" && -x "${INSTALL_DIR}/${BIN_NAME}" ]]; then
    bin="${INSTALL_DIR}/${BIN_NAME}"
  elif command -v "$BIN_NAME" >/dev/null 2>&1; then
    bin="$(command -v "$BIN_NAME")"
  fi
  if [[ -z "$bin" ]]; then
    echo "ERROR: goquark not found; install it first, or pass --dir" >&2
    exit 1
  fi
  make_app "$bin" || exit 1
  exit 0
fi

need curl
# sha256sum or shasum
if command -v sha256sum >/dev/null 2>&1; then
  SHA_CMD=(sha256sum)
elif command -v shasum >/dev/null 2>&1; then
  SHA_CMD=(shasum -a 256)
else
  echo "ERROR: need sha256sum or shasum" >&2
  exit 1
fi

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  armv7l|armv6l) arch=arm ;;
  *)
    echo "ERROR: unsupported architecture: $arch" >&2
    exit 1
    ;;
esac
case "$os" in
  linux|darwin) ;;
  msys*|mingw*|cygwin*)
    os=windows
    ;;
  *)
    echo "ERROR: unsupported OS: $os (use Releases page for Windows .exe)" >&2
    exit 1
    ;;
esac

if [[ -z "$INSTALL_DIR" ]]; then
  if [[ -d "${HOME}/.local/bin" ]] || mkdir -p "${HOME}/.local/bin" 2>/dev/null; then
    INSTALL_DIR="${HOME}/.local/bin"
  elif [[ -w /usr/local/bin ]]; then
    INSTALL_DIR="/usr/local/bin"
  else
    INSTALL_DIR="${HOME}/.local/bin"
    mkdir -p "$INSTALL_DIR"
  fi
else
  mkdir -p "$INSTALL_DIR"
fi

api="https://api.github.com/repos/${REPO}/releases"
if [[ -z "$VERSION" || "$VERSION" == "latest" ]]; then
  echo "==> fetching latest release from ${REPO} …"
  meta="$(curl -fsSL "${api}/latest")"
else
  tag="$VERSION"
  [[ "$tag" == v* ]] || tag="v${tag}"
  echo "==> fetching release ${tag} from ${REPO} …"
  meta="$(curl -fsSL "${api}/tags/${tag}")"
fi

tag="$(printf '%s' "$meta" | sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -1)"
if [[ -z "$tag" ]]; then
  echo "ERROR: could not parse release tag (repo private? no releases?)" >&2
  exit 1
fi
ver="${tag#v}"

# Asset naming matches CI / release: goquark_<ver>_<os>_<arch>[.exe]
ext=""
[[ "$os" == "windows" ]] && ext=".exe"
asset="goquark_${ver}_${os}_${arch}${ext}"
sums="SHA256SUMS"

# Prefer browser_download_url from JSON (simple extract)
asset_url="$(printf '%s' "$meta" | tr ',' '\n' | sed -n 's/.*"browser_download_url"[[:space:]]*:[[:space:]]*"\([^"]*'"${asset}"'\)".*/\1/p' | head -1)"
if [[ -z "$asset_url" ]]; then
  # fallback: constructed URL
  asset_url="https://github.com/${REPO}/releases/download/${tag}/${asset}"
fi
sums_url="https://github.com/${REPO}/releases/download/${tag}/${sums}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

echo "==> download ${asset}"
if ! curl -fL --retry 3 -o "${tmp}/${asset}" "$asset_url"; then
  echo "ERROR: download failed: $asset_url" >&2
  echo "       Check https://github.com/${REPO}/releases for available assets." >&2
  exit 1
fi

echo "==> download ${sums} (checksum)"
# Fail closed: an unverified binary is never installed. Every release built by
# CI publishes SHA256SUMS, so a missing or non-matching entry means something
# is wrong with the release, not with the check.
if ! curl -fL --retry 3 -o "${tmp}/${sums}" "$sums_url"; then
  echo "ERROR: ${sums} not found for ${tag} — refusing to install unverified" >&2
  echo "       ${sums_url}" >&2
  exit 1
fi
(
  cd "$tmp"
  # sha256sum lines are "<hash>  <name>" or "<hash> *<name>"; match the name
  # field exactly so goquark_x_linux_amd64 cannot match ..._amd64.exe.
  expected="$(awk -v want="$asset" \
    '{ name = $2; sub(/^\*/, "", name); if (name == want) { print $1; exit } }' "$sums")"
  if [[ -z "$expected" ]]; then
    echo "ERROR: ${asset} is not listed in ${sums} — refusing to install unverified" >&2
    exit 1
  fi
  actual="$("${SHA_CMD[@]}" "$asset" | awk '{print $1}')"
  if [[ "$expected" != "$actual" ]]; then
    echo "ERROR: checksum mismatch for ${asset}" >&2
    echo "  expected: $expected" >&2
    echo "  actual:   $actual" >&2
    exit 1
  fi
  echo "==> checksum OK"
)

dest="${INSTALL_DIR}/${BIN_NAME}"
[[ "$os" == "windows" ]] && dest="${INSTALL_DIR}/${BIN_NAME}.exe"
chmod +x "${tmp}/${asset}"
# replace atomically
cp "${tmp}/${asset}" "${dest}.new"
mv -f "${dest}.new" "$dest"
chmod +x "$dest"

# Ask on macOS when nothing was chosen. stdin is the script itself under
# `curl … | bash`, so read from the terminal; without one (CI, scripts) skip.
if [[ "$APP_CHOSEN" == "0" && "$(uname -s)" == "Darwin" ]] && { : </dev/tty; } 2>/dev/null; then
  printf 'Add GoQuark.app to %s (open the TUI from Finder/Launchpad/Dock)? [y/N] ' "$APP_DIR" >/dev/tty
  answer=""
  read -r answer </dev/tty || answer=""
  case "$answer" in
    [yY]|[yY][eE][sS]) MAKE_APP=1 ;;
  esac
fi

if [[ "$MAKE_APP" == "1" ]]; then
  make_app "$dest" || true
elif [[ "$(uname -s)" == "Darwin" && ( "$APP_CHOSEN" == "1" || -n "${answer+x}" ) ]]; then
  # Answered no, or --no-app: remember it. Not asked at all (no terminal):
  # leave the question to the TUI.
  decline_app "$dest"
fi

echo
echo "Installed: $dest"
echo "Version:   ${tag}"
if ! command -v "$BIN_NAME" >/dev/null 2>&1; then
  echo
  echo "Note: ${INSTALL_DIR} is not on your PATH. Add:"
  echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
fi
echo
echo "Try:"
echo "  goquark version"
echo "  goquark login"
echo "  goquark tui"
