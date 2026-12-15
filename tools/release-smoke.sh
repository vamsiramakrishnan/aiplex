#!/usr/bin/env bash
# Emulates the release archive for this machine and checks the first run of a
# user who installs only the single-binary archive (no clone, no Go, no Node on PATH):
#
#   1. builds the Console (when Node is available), runs `goreleaser check` and
#      a snapshot build that skips docker, signing and SBOM, verifying the single-
#      binary archive, native Linux packages (.deb/.rpm/.apk), and Homebrew formula;
#   2. packs the unified `aiplex` binary as GoReleaser does, plus checksums.txt;
#   3. installs that archive with install.sh (AIPLEX_DOWNLOAD_BASE=file://...)
#      into an empty directory, with an empty HOME and a PATH without Go;
#   4. runs aiplex version, aiplex serve --help, aiplex dev --detach, a chat
#      request, aiplex usage records, aiplex dev status, aiplex dev stop, and
#      install.sh --uninstall.
#
#   bash tools/release-smoke.sh            # or: make release-smoke
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORK="$(mktemp -d)"
DEV_HOME="$WORK/home"
trap 'HOME="$DEV_HOME" "$WORK/install/aiplex" dev stop >/dev/null 2>&1 || true; rm -rf "$WORK"' EXIT

step() { printf '\n==> %s\n' "$*"; }
fail() { printf '\nRELEASE SMOKE FAILED: %s\n' "$*" >&2; exit 1; }

OS="$(go env GOOS)"; ARCH="$(go env GOARCH)"
VERSION="0.0.0-smoke"
COMMIT="$(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
DIST="$WORK/dist"; STAGE="$WORK/stage"
mkdir -p "$DIST" "$STAGE" "$DEV_HOME" "$WORK/install"

step "Console"
if command -v npm >/dev/null; then
    (cd "$ROOT/console" && npm ci --no-audit --no-fund >/dev/null && npm run build >/dev/null) || fail "console build"
else
    echo "npm not found: the archive will carry the placeholder Console (aiplex version says so)"
fi

step "Packaging unit tests"
(cd "$ROOT" && python3 -B -m unittest discover -s tools -p 'test_*.py' -v) || fail "packaging tests"

step "goreleaser check and snapshot (no publish, no docker images, no signing, no SBOM)"
GORELEASER_VERSION="v2.20.0"
GR="$(command -v goreleaser || true)"
if [ -z "$GR" ] || ! "$GR" --version 2>/dev/null | grep -F "${GORELEASER_VERSION#v}"; then
    if [ -x "$HOME/.local/bin/goreleaser" ] && "$HOME/.local/bin/goreleaser" --version 2>/dev/null | grep -F "${GORELEASER_VERSION#v}"; then
        GR="$HOME/.local/bin/goreleaser"
    else
        echo "installing goreleaser $GORELEASER_VERSION with go install"
        go install "github.com/goreleaser/goreleaser/v2@$GORELEASER_VERSION" || fail "go install goreleaser"
        GR="$(go env GOPATH)/bin/goreleaser"
    fi
fi
[ -s "$ROOT/console/built/index.html" ] || fail "console/built/index.html is missing: goreleaser's before hook needs the built Console"
(cd "$ROOT" && "$GR" check) || fail "goreleaser check"
(cd "$ROOT" && "$GR" release --snapshot --clean --skip=publish,docker,sign,sbom) || fail "goreleaser snapshot"
mv "$ROOT/dist" "$WORK/goreleaser-dist" || fail "snapshot output directory dist/ not found"
[ -s "$WORK/goreleaser-dist/checksums.txt" ] || fail "snapshot has no checksums.txt"
SNAP_ARCHIVE="$(ls "$WORK/goreleaser-dist"/aiplex_*_"$OS"_"$ARCH".tar.gz 2>/dev/null | head -n 1 || true)"
[ -n "$SNAP_ARCHIVE" ] || fail "snapshot has no archive for $OS/$ARCH"
tar -tzf "$SNAP_ARCHIVE" > "$WORK/archive.list" || fail "cannot read snapshot archive"
grep -Fx aiplex "$WORK/archive.list" || fail "snapshot archive lacks aiplex"
if grep -Fx aiplex-api "$WORK/archive.list"; then
    fail "snapshot archive unexpectedly includes separate aiplex-api binary"
fi
ls "$WORK/goreleaser-dist"/aiplex_*_linux_amd64.deb \
   "$WORK/goreleaser-dist"/aiplex_*_linux_amd64.rpm \
   "$WORK/goreleaser-dist"/aiplex_*_linux_amd64.apk >/dev/null || fail "snapshot missing native Linux packages"

for arch in amd64 arm64; do
    broker=("$WORK/goreleaser-dist"/aiplex-broker_*_linux_"$arch".tar.gz)
    [[ ${#broker[@]} -eq 1 && -s "${broker[0]}" ]] || fail "missing or ambiguous Linux $arch broker bundle"
    tar -tzf "${broker[0]}" > "$WORK/broker.list" || fail "cannot read broker archive"
    for member in aiplex-broker aiplex-broker-enroll LICENSE examples/process-broker/{aiplex-broker.socket,aiplex-broker@.service,assignment.json,broker.json,verifier.json}; do
        grep -Fxq "$member" "$WORK/broker.list" || fail "Linux $arch broker bundle lacks $member"
    done
done

SNAP_VER="$(basename "$SNAP_ARCHIVE" | sed "s/^aiplex_//; s/_${OS}_${ARCH}\.tar\.gz$//")"
python3 "$ROOT/tools/homebrew_formula.py" \
    --version "$SNAP_VER" \
    --checksums "$WORK/goreleaser-dist/checksums.txt" \
    --output "$WORK/aiplex.rb" || fail "homebrew formula render"
grep -q 'bin.install "aiplex"' "$WORK/aiplex.rb" || fail "homebrew formula missing bin.install"

step "Build unified aiplex binary ($OS/$ARCH, release ldflags)"
(cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION -X main.commit=$COMMIT" -o "$STAGE/aiplex" ./cmd/aiplex-cli) || fail "build aiplex"
cp "$ROOT/LICENSE" "$ROOT/README.md" "$ROOT/CHANGELOG.md" "$STAGE/"

step "Pack single-binary aiplex_${VERSION}_${OS}_${ARCH}.tar.gz"
ARCHIVE="aiplex_${VERSION}_${OS}_${ARCH}.tar.gz"
tar -czf "$DIST/$ARCHIVE" -C "$STAGE" aiplex LICENSE README.md CHANGELOG.md
(cd "$DIST" && if command -v sha256sum >/dev/null; then sha256sum "$ARCHIVE"; else shasum -a 256 "$ARCHIVE"; fi) > "$DIST/checksums.txt"
tar -tzf "$DIST/$ARCHIVE"

step "install.sh --dry-run and install from local archive"
mkdir -p "$WORK/download/v$VERSION" && cp "$DIST"/* "$WORK/download/v$VERSION/"
AIPLEX_DOWNLOAD_BASE="file://$WORK/download/" AIPLEX_INSTALL_DIR="$WORK/install" HOME="$DEV_HOME" \
    bash "$ROOT/install.sh" --version "v$VERSION" --dry-run | grep -F "Dry run" || fail "install.sh --dry-run"
AIPLEX_DOWNLOAD_BASE="file://$WORK/download/" AIPLEX_INSTALL_DIR="$WORK/install" HOME="$DEV_HOME" XDG_DATA_HOME="$DEV_HOME/.local/share" SHELL=/bin/bash \
    bash "$ROOT/install.sh" --version "v$VERSION" --completions || fail "install.sh"
[ -s "$DEV_HOME/.local/share/bash-completion/completions/aiplex" ] || fail "bash completion not installed"

CLEAN_PATH="$WORK/install:/usr/bin:/bin"
run() { env -i HOME="$DEV_HOME" PATH="$CLEAN_PATH" TERM=dumb "$@"; }

step "aiplex version and serve --help"
run aiplex version | tee "$WORK/version.txt"
grep -q "aiplex version $VERSION" "$WORK/version.txt" || fail "version"
grep -q "api:      built-in (aiplex serve)" "$WORK/version.txt" || fail "expected built-in API status"
run aiplex serve --help | grep -F "Run the AIPlex API server" || fail "serve --help"

step "aiplex dev --detach (single binary, no aiplex-api, no Go on PATH, no source tree)"
PORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
CPORT=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
(cd "$WORK" && run aiplex dev --detach --port "$PORT" --console-port "$CPORT") || fail "aiplex dev --detach"

step "chat request through the local access point"
eval "$(run aiplex dev env)"
curl --noproxy '*' -fsS "$AIPLEX_URL/ap/local/v1/chat/completions" -H "Authorization: Bearer $AIPLEX_TOKEN" \
    -H "Content-Type: application/json" -d '{"model":"mock-gpt","messages":[{"role":"user","content":"hi"}]}' | grep -F "mock model" || fail "chat"

step "aiplex usage records / dev status / dev stop"
run aiplex usage records | grep -F mock-gpt || fail "usage records"
run aiplex dev status || fail "dev status"
run aiplex dev stop || fail "dev stop"
if run aiplex dev status >/dev/null 2>&1; then fail "dev status after stop"; fi

step "install.sh --uninstall"
AIPLEX_INSTALL_DIR="$WORK/install" HOME="$DEV_HOME" bash "$ROOT/install.sh" --uninstall || fail "uninstall"
[ ! -e "$WORK/install/aiplex" ] || fail "aiplex still present after uninstall"

printf '\nRelease smoke passed (%s/%s, single binary).\n' "$OS" "$ARCH"
