#!/usr/bin/env bash
#
# menshen installer script.
#
# Repositories:
#   GitHub:  https://github.com/jiacai2050/menshen
#   AtomGit: https://atomgit.com/jiacai2050/menshen (China mirror)
#   Docs:    https://jiacai2050.github.io/menshen/
#
# Usage:
#   curl -fsSL https://jiacai2050.github.io/menshen/install.sh | bash
#   curl -fsSL https://jiacai2050.github.io/menshen/install.sh | bash -s -- --version v1.7.0 --prefix /usr/local/bin
#   curl -fsSL https://jiacai2050.github.io/menshen/install.sh | bash -s -- --china
#

set -euo pipefail

REPO="jiacai2050/menshen"
BINARY_NAME="menshen"
GITHUB_URL="https://github.com/${REPO}"
ATOMGIT_URL="https://atomgit.com/${REPO}"

# Default values
VERSION="latest"
INSTALL_DIR="${HOME}/.local/bin"
CHINA=false

# Help message
usage() {
    echo "Usage: $0 [options]"
    echo "Options:"
    echo "  -v, --version <ver>      Release version (e.g. v1.0.0), default is latest"
    echo "  -p, --prefix <dir>       Directory to install binary, default is ~/.local/bin"
    echo "  --china                  Force AtomGit mirror for downloads (auto-detected if omitted)"
    echo "  -h, --help               Show this help message"
    exit 1
}

# Parse arguments
while [ "$#" -gt 0 ]; do
    case "$1" in
        --version|-v)
            if [ -n "${2:-}" ]; then
                VERSION="$2"
                shift 2
            else
                echo "Error: --version requires an argument"
                usage
            fi
            ;;
        --prefix|-p)
            if [ -n "${2:-}" ]; then
                INSTALL_DIR="$2"
                shift 2
            else
                echo "Error: --prefix requires an argument"
                usage
            fi
            ;;
        --china)
            CHINA=true
            shift
            ;;
        --help|-h)
            usage
            ;;
        *)
            echo "Unknown argument: $1"
            usage
            ;;
    esac
done

# Detect OS
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$OS" in
    linux*)  OS="linux" ;;
    darwin*) OS="darwin" ;;
    *) echo "Unsupported OS: $OS"; exit 1 ;;
esac

# Detect Architecture
ARCH=$(uname -m)
case "$ARCH" in
    x86_64) ARCH="x86_64" ;;
    arm64|aarch64) ARCH="arm64" ;;
    *) echo "Unsupported architecture: $ARCH"; exit 1 ;;
esac

# Detect whether to use China mirror via timezone, falling back to GeoIP when timezone is inconclusive
detect_china() {
    tz_info="${TZ:-}"
    if [ -z "$tz_info" ] && [ -L /etc/localtime ]; then
        tz_info=$(readlink /etc/localtime 2>/dev/null || true)
    fi
    if [ -z "$tz_info" ] && [ -r /etc/timezone ]; then
        tz_info=$(tr -d '[:space:]' < /etc/timezone 2>/dev/null || true)
    fi

    case "$tz_info" in
        *zoneinfo/*) tz_info="${tz_info#*zoneinfo/}" ;;
    esac
    tz_info="${tz_info#:}"

    case "$tz_info" in
        Asia/Shanghai|Asia/Chongqing|Asia/Harbin|Asia/Urumqi|Asia/Kashgar|PRC)
            echo "Detected China timezone (${tz_info}), using AtomGit mirror..."
            return 0
            ;;
        ""|UTC|Etc/UTC|GMT|Etc/GMT|Etc/GMT+0|Etc/GMT-0|Etc/GMT0|Etc/Greenwich|Etc/Universal|Etc/Zulu|Universal|Zulu|POSIX)
            # Inconclusive timezone (e.g. UTC on servers/containers), fall back to GeoIP
            ;;
        */*)
            # Explicit non-China IANA timezone
            return 1
            ;;
        *)
            # Ambiguous TZ format, fall back to GeoIP
            ;;
    esac

    loc=$(curl -fsSL --connect-timeout 2 --max-time 3 "https://www.cloudflare.com/cdn-cgi/trace" 2>/dev/null | grep '^loc=' | cut -d= -f2 | tr -d '\r' || true)
    if [ "$loc" = "CN" ]; then
        echo "Detected China IP via GeoIP, using AtomGit mirror..."
        return 0
    fi
    return 1
}

if [ "$CHINA" = false ] && detect_china; then
    CHINA=true
fi

# Resolve 'latest' version if needed
if [ "$VERSION" = "latest" ]; then
    echo "Resolving latest version..."
    if [ "$CHINA" = true ]; then
        LATEST_TAG=$(curl -fsSL "${ATOMGIT_URL}.git/info/refs?service=git-upload-pack" 2>/dev/null | tr '\000' '\n' | grep -oE 'refs/tags/v[0-9]+\.[0-9]+\.[0-9]+' | sed 's|refs/tags/v||' | sort -t. -k1,1n -k2,2n -k3,3n | tail -n 1 || true)
        if [ -n "$LATEST_TAG" ]; then
            VERSION="v${LATEST_TAG}"
        fi
    fi
    if [ "$VERSION" = "latest" ]; then
        # Use redirect-based approach to avoid GitHub API rate limits
        VERSION=$(curl -sI "${GITHUB_URL}/releases/latest" 2>/dev/null | grep -i '^location:' | sed -E 's|.*/tag/([^ ]+).*|\1|' | tr -d '\r' || true)
        # Fallback to API (with optional GITHUB_TOKEN for higher rate limits)
        if [ -z "$VERSION" ]; then
            curl_args=(-fsSL)
            if [ -n "${GITHUB_TOKEN:-}" ]; then
                curl_args+=(-H "Authorization: token ${GITHUB_TOKEN}")
            fi
            VERSION=$(curl "${curl_args[@]}" "https://api.github.com/repos/${REPO}/releases/latest" 2>/dev/null | grep '"tag_name":' | sed -E 's/.*"([^"]+)".*/\1/' || true)
        fi
    fi
fi

if [ -z "$VERSION" ]; then
    echo "Could not resolve latest version for ${REPO}. You can:"
    echo "  1. Specify a version explicitly: $0 --version v1.0.0"
    echo "  2. Set GITHUB_TOKEN to avoid API rate limits"
    exit 1
fi

# Use a temporary directory for download and extraction
TMP_DIR=$(mktemp -d)
trap 'rm -rf "$TMP_DIR"' EXIT

FILE_NAME="${BINARY_NAME}_${VERSION}_${OS}_${ARCH}.tar.gz"
if [ "$CHINA" = true ]; then
    DOWNLOAD_URL="${ATOMGIT_URL}/releases/download/${VERSION}/${FILE_NAME}"
else
    DOWNLOAD_URL="${GITHUB_URL}/releases/download/${VERSION}/${FILE_NAME}"
fi

echo "Downloading ${BINARY_NAME} ${VERSION} for ${OS}/${ARCH} from ${DOWNLOAD_URL}..."
curl -fL "$DOWNLOAD_URL" -o "${TMP_DIR}/${FILE_NAME}"

echo "Extracting..."
tar -xzf "${TMP_DIR}/${FILE_NAME}" -C "$TMP_DIR" "${BINARY_NAME}"

chmod +x "${TMP_DIR}/${BINARY_NAME}"

# Ensure install directory exists
mkdir -p "${INSTALL_DIR}"

if [ -w "${INSTALL_DIR}" ]; then
    mv "${TMP_DIR}/${BINARY_NAME}" "${INSTALL_DIR}/"
else
    echo "Need sudo permissions to move binary to ${INSTALL_DIR}"
    sudo mv "${TMP_DIR}/${BINARY_NAME}" "${INSTALL_DIR}/"
fi

echo "Successfully installed ${BINARY_NAME} to ${INSTALL_DIR}/${BINARY_NAME}"

# Check if INSTALL_DIR is in PATH
case ":${PATH}:" in
    *:"${INSTALL_DIR}":*) ;;
    *) echo "Warning: ${INSTALL_DIR} is not in your PATH. You may need to add it to your shell profile." ;;
esac

"${INSTALL_DIR}/${BINARY_NAME}" -version
