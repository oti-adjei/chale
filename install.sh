#!/usr/bin/env sh
# chale installer.
#
#   curl -fsSL https://raw.githubusercontent.com/oti-adjei/chale/main/install.sh | sh
#
# Downloads the prebuilt binaries for your platform and verifies their checksum.
# Inside a source checkout, or with --from-source, it builds with Go instead.
#
#   PREFIX=/usr/local   install there instead of ~/.local (may need sudo)
#   VERSION=v0.1.0      install a specific release (default: latest)
#   --no-watch          skip chale-watch, the gateway bot
#   --from-source       build rather than download
set -eu

REPO="oti-adjei/chale"
WATCH=1
FROM_SOURCE=0

for arg in "$@"; do
  case "$arg" in
    --no-watch) WATCH=0 ;;
    --from-source) FROM_SOURCE=1 ;;
    -h|--help) sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown option: $arg" >&2; exit 2 ;;
  esac
done

PREFIX="${PREFIX:-$HOME/.local}"
BIN="$PREFIX/bin"

say() { printf '  %s\n' "$1"; }
die() { printf 'install: %s\n' "$1" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "$1 is required but not installed"; }

printf '\nchale installer\n───────────────\n\n'

# --- platform -----------------------------------------------------------
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$os" in
  darwin|linux) ;;
  *) die "unsupported OS: $os (chale ships binaries for macOS and Linux; try --from-source)" ;;
esac
case "$(uname -m)" in
  arm64|aarch64) arch=arm64 ;;
  x86_64|amd64)  arch=amd64 ;;
  *) die "unsupported architecture: $(uname -m) (try --from-source)" ;;
esac

mkdir -p "$BIN" || die "cannot create $BIN"
[ -w "$BIN" ] || die "$BIN is not writable. Try: PREFIX=\$HOME/.local sh install.sh"

# --- source build -------------------------------------------------------
# Building is the right path inside a checkout: it installs what you have
# locally rather than silently replacing it with a published release.
if [ "$FROM_SOURCE" = "1" ] || [ -f go.mod ]; then
  grep -q "^module github.com/oti-adjei/chale$" go.mod 2>/dev/null || [ "$FROM_SOURCE" = "1" ] || {
    FROM_SOURCE=0
  }
  if [ "$FROM_SOURCE" = "1" ] || grep -q "^module github.com/oti-adjei/chale$" go.mod 2>/dev/null; then
    need go
    say "building from source ($(go version | cut -d' ' -f3))"
    say "destination: $BIN"
    printf '\n  chale… '
    CGO_ENABLED=0 go build -ldflags="-s -w" -o "$BIN/chale" . || die "build failed"
    printf 'ok\n'
    if [ "$WATCH" = "1" ]; then
      printf '  chale-watch… '
      ( cd watch && CGO_ENABLED=0 go build -ldflags="-s -w" -o "$BIN/chale-watch" . ) || die "build failed"
      printf 'ok\n'
    fi
    installed=1
  fi
fi

# --- download -----------------------------------------------------------
if [ "${installed:-0}" != "1" ]; then
  need curl
  need tar

  if [ -z "${VERSION:-}" ]; then
    say "finding the latest release…"
    VERSION=$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" \
      | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)
    [ -n "$VERSION" ] || die "could not determine the latest release; pass VERSION=v0.1.0"
  fi
  ver="${VERSION#v}"
  name="chale_${ver}_${os}_${arch}"
  base="https://github.com/$REPO/releases/download/$VERSION"

  say "version:     $VERSION"
  say "platform:    ${os}/${arch}"
  say "destination: $BIN"
  printf '\n'

  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT HUP INT TERM

  printf '  downloading… '
  curl -fsSL -o "$tmp/$name.tar.gz" "$base/$name.tar.gz" \
    || die "no build for ${os}/${arch} in $VERSION"
  printf 'ok\n'

  # Verify before unpacking anything.
  printf '  verifying checksum… '
  if curl -fsSL -o "$tmp/$name.tar.gz.sha256" "$base/$name.tar.gz.sha256" 2>/dev/null; then
    expected=$(awk '{print $1}' "$tmp/$name.tar.gz.sha256")
    if command -v shasum >/dev/null 2>&1; then
      actual=$(shasum -a 256 "$tmp/$name.tar.gz" | awk '{print $1}')
    elif command -v sha256sum >/dev/null 2>&1; then
      actual=$(sha256sum "$tmp/$name.tar.gz" | awk '{print $1}')
    else
      actual=""
    fi
    if [ -z "$actual" ]; then
      printf 'skipped (no sha256 tool)\n'
    elif [ "$expected" = "$actual" ]; then
      printf 'ok\n'
    else
      die "checksum mismatch — expected $expected, got $actual. Not installing."
    fi
  else
    printf 'no checksum published, skipping\n'
  fi

  tar -C "$tmp" -xzf "$tmp/$name.tar.gz" || die "could not unpack the archive"
  install -m 0755 "$tmp/$name/chale" "$BIN/chale" || die "could not install to $BIN"
  if [ "$WATCH" = "1" ] && [ -f "$tmp/$name/chale-watch" ]; then
    install -m 0755 "$tmp/$name/chale-watch" "$BIN/chale-watch"
  fi
fi

printf '\n'
say "installed:"
say "  $BIN/chale"
[ "$WATCH" = "1" ] && [ -f "$BIN/chale-watch" ] && say "  $BIN/chale-watch"
printf '\n'

case ":${PATH}:" in
  *":$BIN:"*) ;;
  *)
    say "WARNING: $BIN is not on your PATH. Add to your shell profile:"
    printf '\n      export PATH="%s:$PATH"\n\n' "$BIN"
    ;;
esac

say "Next: chale setup"
printf '\n'
