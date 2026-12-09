#!/usr/bin/env bash
# DriftGuard installer: downloads the static binary for this OS/arch from the
# project's GitHub Releases.
#
#   Env overrides:
#     DRIFTGUARD_REPO         owner/repo (default: dikshant-devops/DriftGaurd)
#     DRIFTGUARD_VERSION      release tag, or "latest" (default: latest)
#     DRIFTGUARD_INSTALL_DIR  install directory (default: /usr/local/bin)
#     DRIFTGUARD_BASE_URL     override the full base URL of the assets (advanced)
#     DRIFTGUARD_INSECURE_SKIP_VERIFY=1  install without checksums.txt (air-gapped mirrors only)
set -euo pipefail

REPO="${DRIFTGUARD_REPO:-dikshant-devops/DriftGaurd}"
VERSION="${DRIFTGUARD_VERSION:-latest}"
INSTALL_DIR="${DRIFTGUARD_INSTALL_DIR:-/usr/local/bin}"

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"
case "$arch" in
	x86_64 | amd64) arch="amd64" ;;
	arm64 | aarch64) arch="arm64" ;;
	*)
		echo "unsupported architecture: $arch" >&2
		exit 1
		;;
esac
case "$os" in
	linux | darwin) ;;
	*)
		echo "unsupported OS: $os" >&2
		exit 1
		;;
esac

asset="driftguard-${os}-${arch}"

if [ -n "${DRIFTGUARD_BASE_URL:-}" ]; then
	url="${DRIFTGUARD_BASE_URL}/${asset}"
	sums="${DRIFTGUARD_BASE_URL}/checksums.txt"
elif [ "$VERSION" = "latest" ]; then
	url="https://github.com/${REPO}/releases/latest/download/${asset}"
	sums="https://github.com/${REPO}/releases/latest/download/checksums.txt"
else
	url="https://github.com/${REPO}/releases/download/${VERSION}/${asset}"
	sums="https://github.com/${REPO}/releases/download/${VERSION}/checksums.txt"
fi

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

echo "Downloading ${url}"
curl -fsSL "$url" -o "$tmp/driftguard"

# Integrity is mandatory: no checksum, no install. (DRIFTGUARD_INSECURE_SKIP_VERIFY=1
# exists only for air-gapped mirrors that serve no checksums.txt.)
if curl -fsSL "$sums" -o "$tmp/checksums.txt"; then
	expected="$(awk -v a="$asset" '$2 == a || $2 == "*"a {print $1}' "$tmp/checksums.txt")"
	if [ -z "$expected" ]; then
		echo "error: ${asset} is not listed in checksums.txt; refusing to install" >&2
		exit 1
	fi
	if command -v sha256sum >/dev/null 2>&1; then
		actual="$(sha256sum "$tmp/driftguard" | awk '{print $1}')"
	else
		actual="$(shasum -a 256 "$tmp/driftguard" | awk '{print $1}')"
	fi
	if [ "$expected" != "$actual" ]; then
		echo "error: checksum mismatch for ${asset} (expected ${expected}, got ${actual}); refusing to install" >&2
		exit 1
	fi
	echo "Checksum verified (sha256 ${actual})"
elif [ "${DRIFTGUARD_INSECURE_SKIP_VERIFY:-}" = "1" ]; then
	echo "warning: checksums.txt unavailable and DRIFTGUARD_INSECURE_SKIP_VERIFY=1; installing UNVERIFIED binary" >&2
else
	echo "error: could not download ${sums}; refusing to install an unverified binary" >&2
	exit 1
fi

chmod +x "$tmp/driftguard"
echo "Installing to ${INSTALL_DIR}/driftguard"
if [ -w "$INSTALL_DIR" ]; then
	mv "$tmp/driftguard" "${INSTALL_DIR}/driftguard"
else
	sudo mv "$tmp/driftguard" "${INSTALL_DIR}/driftguard"
fi

# Use the absolute path (INSTALL_DIR may not be on PATH) and never fail the
# script on this final informational line.
echo "Installed: $("${INSTALL_DIR}/driftguard" version | head -n1 || true)"
