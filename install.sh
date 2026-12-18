#!/usr/bin/env sh
# Install chale from source.
#
#   ./install.sh                     -> ~/.local/bin
#   PREFIX=/usr/local ./install.sh   -> /usr/local/bin (may need sudo)
#   ./install.sh --no-watch          -> skip the gateway bot
#
# Requires Go. Once the repository is public this is replaced by a one-line
# curl installer that downloads prebuilt binaries instead; see README.
set -eu

WATCH=1
for arg in "$@"; do
  case "$arg" in
    --no-watch) WATCH=0 ;;
    -h|--help) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown option: $arg" >&2; exit 2 ;;
  esac
done

# Resolve the destination. ~/.local/bin is the default because it survives a Go
# toolchain upgrade — GOBIN under a version-managed Go install does not.
PREFIX="${PREFIX:-$HOME/.local}"
BIN="$PREFIX/bin"

say() { printf '  %s\n' "$1"; }
die() { printf 'install: %s\n' "$1" >&2; exit 1; }

printf '\nchale installer\n───────────────\n\n'

command -v go >/dev/null 2>&1 || die "Go is required to build from source. Install it (e.g. \`mise use -g go@latest\`) and retry."

# Run from the repository root regardless of where the script was invoked.
SRC="$(cd "$(dirname "$0")" && pwd)"
cd "$SRC"
[ -f go.mod ] || die "run this from the chale repository ($SRC has no go.mod)"

say "source:      $SRC"
say "destination: $BIN"
say "go:          $(go version | cut -d' ' -f3)"
printf '\n'

mkdir -p "$BIN" || die "cannot create $BIN"
[ -w "$BIN" ] || die "$BIN is not writable. Try: PREFIX=\$HOME/.local $0"

printf '  building chale… '
CGO_ENABLED=0 go build -ldflags="-s -w" -o "$BIN/chale" . || die "build failed"
printf 'ok\n'

if [ "$WATCH" = "1" ]; then
  printf '  building chale-watch… '
  ( cd watch && CGO_ENABLED=0 go build -ldflags="-s -w" -o "$BIN/chale-watch" . ) || die "build failed"
  printf 'ok\n'
fi

printf '\n'
say "installed:"
say "  $BIN/chale"
[ "$WATCH" = "1" ] && say "  $BIN/chale-watch"
printf '\n'

# Warn rather than silently install something unreachable.
case ":${PATH}:" in
  *":$BIN:"*) ;;
  *)
    say "WARNING: $BIN is not on your PATH."
    say "Add this to your shell profile:"
    printf '\n      export PATH="%s:$PATH"\n\n' "$BIN"
    ;;
esac

say "Next: chale setup"
printf '\n'
