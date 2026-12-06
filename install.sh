#!/usr/bin/env bash
# AIPlex — Single-Binary Installer
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/vamsiramakrishnan/aiplex/main/install.sh | bash
#   curl -fsSL ... | bash -s -- --version v0.1.0
#   curl -fsSL ... | bash -s -- --prefix ~/.local --completions
#   curl -fsSL ... | bash -s -- --verify-attestation
#   curl -fsSL ... | bash -s -- --dry-run
#   curl -fsSL ... | bash -s -- --uninstall
#
# Installs the unified `aiplex` binary (CLI + `aiplex serve` + `aiplex dev` +
# embedded Console + `aiplex mcp serve`) to ~/.local/bin (AIPLEX_INSTALL_DIR or
# --prefix/--dir). Every download is verified against checksums.txt (fail closed)
# and smoke-tested in a staging directory before replacing the installed binary.
# Nothing runs with sudo.

set -euo pipefail

REPO="vamsiramakrishnan/aiplex"
PREFIX=""
INSTALL_DIR="${AIPLEX_INSTALL_DIR:-$HOME/.local/bin}"
DOWNLOAD_BASE="${AIPLEX_DOWNLOAD_BASE:-https://github.com/${REPO}/releases/download}"
VERSION="latest"
DRY_RUN=0
VERIFY_ATTESTATION=0
VERIFY_COSIGN=0
INSTALL_COMPLETIONS=0
NO_MODIFY_PATH=0
UNINSTALL=0

usage() {
    cat <<'EOF'
AIPlex — Single-Binary Installer

Usage:
  install.sh [options] [vX.Y.Z]

Options:
  --version <ver>       Install a specific release (default: latest)
  --prefix <dir>        Install into <dir>/bin (default: ~/.local)
  --dir <dir>           Install binary directly into <dir> (default: ~/.local/bin)
  --completions         Install shell completions for bash/zsh/fish when detected
  --verify-attestation  Verify archive provenance with `gh attestation verify`
  --verify-cosign       Verify checksums.txt with keyless `cosign verify-blob`
  --no-modify-path      Do not print shell profile modification suggestions
  --dry-run             Show detected platform, URL, and target path without installing
  --uninstall           Remove the installed `aiplex` binary from the install directory
  -h, --help            Show this help

Environment:
  AIPLEX_INSTALL_DIR    Target bin directory (overridden by --prefix / --dir)
  AIPLEX_DOWNLOAD_BASE  Release download base URL (for mirrors and tests)
EOF
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --version) [[ $# -ge 2 ]] || { echo "--version needs a value, e.g. --version v0.1.0" >&2; exit 1; }; VERSION="$2"; shift 2 ;;
        --version=*) VERSION="${1#--version=}"; shift ;;
        --prefix) [[ $# -ge 2 ]] || { echo "--prefix needs a directory" >&2; exit 1; }; PREFIX="${2%/}"; INSTALL_DIR="${PREFIX}/bin"; shift 2 ;;
        --prefix=*) PREFIX="${1#--prefix=}"; PREFIX="${PREFIX%/}"; INSTALL_DIR="${PREFIX}/bin"; shift ;;
        --dir) [[ $# -ge 2 ]] || { echo "--dir needs a directory" >&2; exit 1; }; INSTALL_DIR="${2%/}"; shift 2 ;;
        --dir=*) INSTALL_DIR="${1#--dir=}"; INSTALL_DIR="${INSTALL_DIR%/}"; shift ;;
        --completions) INSTALL_COMPLETIONS=1; shift ;;
        --verify-attestation) VERIFY_ATTESTATION=1; shift ;;
        --verify-cosign) VERIFY_COSIGN=1; shift ;;
        --no-modify-path) NO_MODIFY_PATH=1; shift ;;
        --dry-run) DRY_RUN=1; shift ;;
        --uninstall) UNINSTALL=1; shift ;;
        -h|--help) usage; exit 0 ;;
        v[0-9]*) VERSION="$1"; shift ;;
        *) echo "unknown argument: $1 (run with --help for usage)" >&2; exit 1 ;;
    esac
done

DOWNLOAD_BASE="${DOWNLOAD_BASE%/}"

if [[ -t 1 && -z "${NO_COLOR:-}" ]]; then
    RED='\033[0;31m'; GREEN='\033[0;32m'; BLUE='\033[0;34m'; YELLOW='\033[0;33m'; NC='\033[0m'
else
    RED=''; GREEN=''; BLUE=''; YELLOW=''; NC=''
fi
info() { echo -e "${BLUE}[INFO]${NC}  $*"; }
warn() { echo -e "${YELLOW}[WARN]${NC}  $*"; }
ok()   { echo -e "${GREEN}[OK]${NC}    $*"; }
err()  { echo -e "${RED}[ERROR]${NC} $*" >&2; exit 1; }

if [[ "$VERSION" != "latest" ]]; then
    [[ "$VERSION" =~ ^v?[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?$ ]] \
        || err "invalid version '${VERSION}' (expected latest or vX.Y.Z)"
    [[ "$VERSION" == v* ]] || VERSION="v${VERSION}"
fi

# ─── HTTP download helper (curl or wget) ───────────────────
fetch_file() {
    local url="$1" dest="$2"
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL "$url" -o "$dest" 2>/dev/null
    elif command -v wget >/dev/null 2>&1; then
        wget -qO "$dest" "$url" 2>/dev/null
    else
        err "curl or wget is required"
    fi
}

fetch_stdout() {
    local url="$1"
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL "$url" 2>/dev/null
    elif command -v wget >/dev/null 2>&1; then
        wget -qO- "$url" 2>/dev/null
    else
        err "curl or wget is required"
    fi
}

# ─── Detect platform ───────────────────────────────────────
detect_platform() {
    OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
    ARCH="$(uname -m)"
    case "$ARCH" in
        x86_64|amd64)  ARCH="amd64" ;;
        aarch64|arm64) ARCH="arm64" ;;
        *) err "Unsupported architecture: $ARCH" ;;
    esac
    case "$OS" in
        linux|darwin) ;;
        mingw*|msys*|cygwin*) OS="windows" ;;
        *) err "Unsupported OS: $OS" ;;
    esac
}

# ─── Uninstall ─────────────────────────────────────────────
do_uninstall() {
    detect_platform
    local suffix=""
    [[ "$OS" == "windows" ]] && suffix=".exe"
    local removed=0
    for name in "aiplex${suffix}" "aiplex-api${suffix}"; do
        if [[ -e "${INSTALL_DIR}/${name}" ]]; then
            rm -f "${INSTALL_DIR}/${name}"
            ok "Removed ${INSTALL_DIR}/${name}"
            removed=1
        fi
    done
    if [[ "$removed" == "0" ]]; then
        info "No aiplex binary found in ${INSTALL_DIR}"
    fi
}

# ─── Resolve version ──────────────────────────────────────
resolve_version() {
    if [[ "$VERSION" == "latest" ]]; then
        # Prefer the web redirect (never subject to the 60 req/hr unauthenticated
        # api.github.com rate limit behind corporate NATs and cloud runners).
        local redirect_url=""
        if command -v curl >/dev/null 2>&1; then
            redirect_url="$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest" 2>/dev/null || true)"
        elif command -v wget >/dev/null 2>&1; then
            redirect_url="$(wget --max-redirect=5 --spider -S "https://github.com/${REPO}/releases/latest" 2>&1 | awk '/^[[:space:]]*[Ll]ocation:/ {loc=$2} END {gsub(/\r/, "", loc); print loc}' || true)"
        else
            err "curl or wget is required"
        fi
        if [[ "$redirect_url" == */releases/tag/* ]]; then
            VERSION="${redirect_url##*/releases/tag/}"
            VERSION="${VERSION%%\?*}"
            VERSION="${VERSION%%#*}"
        fi
        if [[ -z "$VERSION" || "$VERSION" == "latest" ]]; then
            local body
            body="$(fetch_stdout "https://api.github.com/repos/${REPO}/releases/latest")" \
                || err "Could not determine the latest release (GitHub redirect and API failed). Specify with: --version v0.1.0"
            VERSION="$(printf '%s\n' "$body" | { grep '"tag_name"' || true; } | head -n 1 | cut -d'"' -f4)"
        fi
        if [[ -z "$VERSION" || "$VERSION" == "latest" ]]; then
            err "Could not determine latest version. Specify with: --version v0.1.0"
        fi
    fi
    VERSION_NUM="${VERSION#v}"
}

# ─── Optional provenance verification ─────────────────────
verify_provenance() {
    local archive_path="$1" checksums_path="$2" tmpdir="$3"
    if [[ "$VERIFY_COSIGN" == "1" ]]; then
        command -v cosign >/dev/null 2>&1 || err "--verify-cosign requested, but cosign is not on PATH"
        fetch_file "${DOWNLOAD_BASE}/${VERSION}/checksums.txt.sig" "${tmpdir}/checksums.txt.sig" \
            || err "Could not download checksums.txt.sig for ${VERSION}"
        fetch_file "${DOWNLOAD_BASE}/${VERSION}/checksums.txt.pem" "${tmpdir}/checksums.txt.pem" \
            || err "Could not download checksums.txt.pem for ${VERSION}"
        cosign verify-blob \
            --certificate "${tmpdir}/checksums.txt.pem" \
            --signature "${tmpdir}/checksums.txt.sig" \
            --certificate-identity-regexp "^https://github\\.com/${REPO}/" \
            --certificate-oidc-issuer "https://token.actions.githubusercontent.com" \
            "$checksums_path" >/dev/null \
            || err "cosign signature verification failed for checksums.txt"
        ok "Cosign signature verified"
    fi
    if [[ "$VERIFY_ATTESTATION" == "1" ]]; then
        command -v gh >/dev/null 2>&1 || err "--verify-attestation requested, but GitHub CLI (gh) is not on PATH"
        gh attestation verify "$archive_path" -R "$REPO" >/dev/null \
            || err "GitHub build provenance attestation verification failed for ${archive_path}"
        ok "GitHub build provenance attestation verified"
    fi
}

# ─── Optional shell completions ───────────────────────────
install_completions() {
    local bin="$1"
    local shell_name
    shell_name="$(basename "${SHELL:-}")"
    case "$shell_name" in
        bash)
            local dir="${XDG_DATA_HOME:-$HOME/.local/share}/bash-completion/completions"
            mkdir -p "$dir"
            "$bin" completion bash > "${dir}/aiplex"
            ok "Installed bash completion → ${dir}/aiplex"
            ;;
        zsh)
            local dir="${XDG_DATA_HOME:-$HOME/.local/share}/zsh/site-functions"
            mkdir -p "$dir"
            "$bin" completion zsh > "${dir}/_aiplex"
            ok "Installed zsh completion → ${dir}/_aiplex"
            ;;
        fish)
            local dir="${XDG_CONFIG_HOME:-$HOME/.config}/fish/completions"
            mkdir -p "$dir"
            "$bin" completion fish > "${dir}/aiplex.fish"
            ok "Installed fish completion → ${dir}/aiplex.fish"
            ;;
        *)
            info "Skipping completions (unrecognised SHELL=${SHELL:-unset}); run 'aiplex completion --help' to configure manually."
            ;;
    esac
}

# ─── Check Homebrew shadowing / macOS quarantine ──────────
check_environment_hints() {
    local suffix="$1"
    if command -v brew >/dev/null 2>&1; then
        local brew_bin
        brew_bin="$(brew --prefix 2>/dev/null || true)/bin/aiplex"
        if [[ -x "$brew_bin" && "$brew_bin" != "${INSTALL_DIR}/aiplex${suffix}" ]]; then
            warn "Homebrew also has ${brew_bin}. Check 'which aiplex' or manage upgrades with 'brew upgrade vamsiramakrishnan/tap/aiplex'."
        fi
    fi
    if [[ "$OS" == "darwin" ]] && command -v xattr >/dev/null 2>&1; then
        if xattr -p com.apple.quarantine "${INSTALL_DIR}/aiplex${suffix}" >/dev/null 2>&1; then
            warn "macOS quarantined ${INSTALL_DIR}/aiplex. If Gatekeeper blocks first run, inspect and clear it with:"
            echo "  xattr -d com.apple.quarantine \"${INSTALL_DIR}/aiplex\""
        fi
    fi
}

# ─── Download + verify + atomic install ───────────────────
install() {
    local ext="tar.gz"
    [[ "$OS" == "windows" ]] && ext="zip"

    local filename="aiplex_${VERSION_NUM}_${OS}_${ARCH}.${ext}"
    local url="${DOWNLOAD_BASE}/${VERSION}/${filename}"

    if [[ "$DRY_RUN" == "1" ]]; then
        info "Dry run — no files will be downloaded or modified:"
        echo "  platform:   ${OS}/${ARCH}"
        echo "  version:    ${VERSION}"
        echo "  archive:    ${url}"
        echo "  checksums:  ${DOWNLOAD_BASE}/${VERSION}/checksums.txt"
        echo "  install to: ${INSTALL_DIR}/aiplex$([[ "$OS" == "windows" ]] && echo ".exe" || true)"
        [[ "$INSTALL_COMPLETIONS" == "1" ]] && echo "  completions: enabled (SHELL=${SHELL:-unset})"
        [[ "$VERIFY_ATTESTATION" == "1" ]] && echo "  attestation: gh attestation verify -R ${REPO}"
        [[ "$VERIFY_COSIGN" == "1" ]] && echo "  cosign:      cosign verify-blob"
        return 0
    fi

    if [[ "$ext" == "zip" ]]; then
        command -v unzip >/dev/null 2>&1 || err "unzip is required to unpack ${filename}"
    else
        command -v tar >/dev/null 2>&1 || err "tar is required to unpack ${filename}"
    fi

    info "Downloading aiplex ${VERSION} for ${OS}/${ARCH}..."

    tmpdir="$(mktemp -d)"
    trap 'rm -rf "${tmpdir:-}"' EXIT

    if ! fetch_file "$url" "${tmpdir}/${filename}"; then
        err "No ${filename} in release ${VERSION}: this release has no build for ${OS}/${ARCH}, or the download failed (${url}). Releases: https://github.com/${REPO}/releases"
    fi

    # Fail closed: every release publishes checksums.txt.
    fetch_file "${DOWNLOAD_BASE}/${VERSION}/checksums.txt" "${tmpdir}/checksums.txt" \
        || err "Could not download checksums.txt for ${VERSION}; refusing to install an unverified archive"
    local want got
    want="$(awk -v f="$filename" '$2 == f || $2 == "*"f {print $1}' "${tmpdir}/checksums.txt")"
    [[ -n "$want" ]] || err "checksums.txt does not list ${filename}"
    if command -v sha256sum >/dev/null 2>&1; then
        got="$(sha256sum "${tmpdir}/${filename}" | awk '{print $1}')"
    elif command -v shasum >/dev/null 2>&1; then
        got="$(shasum -a 256 "${tmpdir}/${filename}" | awk '{print $1}')"
    else
        err "sha256sum or shasum is required to verify the archive checksum"
    fi
    [[ "$want" == "$got" ]] || err "checksum mismatch for ${filename} (expected ${want}, got ${got})"
    ok "SHA-256 checksum verified"

    verify_provenance "${tmpdir}/${filename}" "${tmpdir}/checksums.txt" "$tmpdir"

    local stage="${tmpdir}/stage"
    mkdir -p "$stage"
    if [[ "$ext" == "zip" ]]; then
        unzip -o "${tmpdir}/${filename}" -d "$stage" >/dev/null
    else
        tar -xzf "${tmpdir}/${filename}" -C "$stage"
    fi

    local suffix=""
    [[ "$OS" == "windows" ]] && suffix=".exe"
    [[ -f "${stage}/aiplex${suffix}" ]] || err "archive ${filename} does not contain the aiplex binary"
    chmod +x "${stage}/aiplex${suffix}"

    # Verify the staged binary runs before touching the live install directory.
    "${stage}/aiplex${suffix}" version >/dev/null \
        || err "staged binary failed 'aiplex version' smoke check; aborting without modifying ${INSTALL_DIR}"

    info "Installing to ${INSTALL_DIR}..."
    mkdir -p "$INSTALL_DIR"
    local tmp_target="${INSTALL_DIR}/.aiplex${suffix}.tmp.$$"
    cp "${stage}/aiplex${suffix}" "$tmp_target"
    chmod +x "$tmp_target"
    mv -f "$tmp_target" "${INSTALL_DIR}/aiplex${suffix}"

    # Backwards compatibility: if installing an older archive that still bundled aiplex-api, install it too.
    if [[ -f "${stage}/aiplex-api${suffix}" ]]; then
        local tmp_api="${INSTALL_DIR}/.aiplex-api${suffix}.tmp.$$"
        cp "${stage}/aiplex-api${suffix}" "$tmp_api"
        chmod +x "$tmp_api"
        mv -f "$tmp_api" "${INSTALL_DIR}/aiplex-api${suffix}"
    fi

    if [[ "$INSTALL_COMPLETIONS" == "1" ]]; then
        install_completions "${INSTALL_DIR}/aiplex${suffix}"
    fi

    check_environment_hints "$suffix"
}

# ─── Verify PATH ─────────────────────────────────────────
check_path() {
    [[ "$NO_MODIFY_PATH" == "1" ]] && return 0
    if [[ ":$PATH:" != *":${INSTALL_DIR}:"* ]]; then
        echo ""
        info "Add to your PATH for this shell:"
        echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
        echo ""
        local shell_rc="$HOME/.bashrc"
        [[ "${SHELL:-}" == */zsh ]] && shell_rc="$HOME/.zshrc"
        info "Or permanently:"
        echo "  echo 'export PATH=\"${INSTALL_DIR}:\$PATH\"' >> ${shell_rc}"
    fi
}

# ─── Main ────────────────────────────────────────────────
main() {
    if [[ "$UNINSTALL" == "1" ]]; then
        do_uninstall
        return 0
    fi

    echo ""
    echo "  AIPlex Single-Binary Installer"
    echo ""

    detect_platform
    resolve_version
    install

    [[ "$DRY_RUN" == "1" ]] && return 0

    local suffix=""
    [[ "$OS" == "windows" ]] && suffix=".exe"
    ok "aiplex ${VERSION} installed → ${INSTALL_DIR}/aiplex${suffix}"
    "${INSTALL_DIR}/aiplex${suffix}" version 2>/dev/null | sed 's/^/  /' || true
    check_path

    echo ""
    info "Get started (single binary — CLI, API server, Console & MCP built in):"
    echo "  aiplex dev               # run locally: mock models, MCP tools, Console (no cloud account)"
    echo "  aiplex serve             # run the API server directly"
    echo "  aiplex --help            # every command, grouped by task"
    if [[ "$INSTALL_COMPLETIONS" != "1" ]]; then
        echo ""
        info "Shell completion (or re-run with --completions):"
        echo "  bash: aiplex completion bash > \"\${XDG_DATA_HOME:-\$HOME/.local/share}/bash-completion/completions/aiplex\""
        echo "  zsh:  aiplex completion zsh  > \"\${XDG_DATA_HOME:-\$HOME/.local/share}/zsh/site-functions/_aiplex\""
        echo "  fish: aiplex completion fish > ~/.config/fish/completions/aiplex.fish"
    fi
    echo ""
}

main "$@"
