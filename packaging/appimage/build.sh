#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

VERSION="${VERSION:-v0.1.0}"
ARCH="${ARCH:-$(uname -m)}"
OUT_DIR="${OUT_DIR:-${REPO_ROOT}/dist}"
URUNTIME_VERSION="${URUNTIME_VERSION:-v0.8.5}"
URUNTIME_CACHE="${URUNTIME_CACHE:-${TMPDIR:-/tmp}/ai-usage-tray-uruntime}"
BIN_PATH="${BIN_PATH:-}"
UPDATE_INFO="${UPDATE_INFO:-}"

case "${ARCH}" in
  x86_64|amd64)
    ARCH="x86_64"
    GOARCH="amd64"
    ;;
  aarch64|arm64)
    ARCH="aarch64"
    GOARCH="arm64"
    ;;
  *)
    echo "error: unsupported architecture '${ARCH}' (expected x86_64 or aarch64)" >&2
    exit 1
    ;;
esac

if [[ -z "${UPDATE_INFO}" ]]; then
  UPDATE_INFO="gh-releases-zsync|crnisamuraj|ai-usage-tray|latest|ai-usage-tray-*-${ARCH}.AppImage.zsync"
fi

if ! command -v mksquashfs >/dev/null 2>&1; then
  echo "error: mksquashfs is required (install squashfs-tools)" >&2
  exit 1
fi

WORK_DIR="$(mktemp -d)"
cleanup() {
  rm -rf "${WORK_DIR}"
}
trap cleanup EXIT

APPDIR="${WORK_DIR}/AppDir"
mkdir -p \
  "${APPDIR}/usr/bin" \
  "${APPDIR}/usr/share/icons/hicolor/512x512/apps" \
  "${APPDIR}/usr/share/metainfo" \
  "${OUT_DIR}" \
  "${URUNTIME_CACHE}"

if [[ -n "${BIN_PATH}" ]]; then
  if [[ ! -f "${BIN_PATH}" ]]; then
    echo "error: BIN_PATH does not exist: ${BIN_PATH}" >&2
    exit 1
  fi
  cp "${BIN_PATH}" "${APPDIR}/usr/bin/ai-usage-tray"
else
  echo "==> Building static binary (linux/${GOARCH}, version=${VERSION})"
  (
    cd "${REPO_ROOT}"
    CGO_ENABLED=0 GOOS=linux GOARCH="${GOARCH}" \
      go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
      -o "${APPDIR}/usr/bin/ai-usage-tray" ./cmd/ai-usage-tray
  )
fi
chmod 0755 "${APPDIR}/usr/bin/ai-usage-tray"

ln -sf "usr/bin/ai-usage-tray" "${APPDIR}/AppRun"
cp "${SCRIPT_DIR}/ai-usage-tray.desktop" "${APPDIR}/ai-usage-tray.desktop"
printf 'X-AppImage-Version=%s\n' "${VERSION}" >> "${APPDIR}/ai-usage-tray.desktop"
cp "${SCRIPT_DIR}/ai-usage-tray.png" "${APPDIR}/ai-usage-tray.png"
ln -sf "ai-usage-tray.png" "${APPDIR}/.DirIcon"
cp "${SCRIPT_DIR}/ai-usage-tray.png" "${APPDIR}/usr/share/icons/hicolor/512x512/apps/ai-usage-tray.png"
cp "${SCRIPT_DIR}/io.github.crnisamuraj.AiUsageTray.appdata.xml" \
  "${APPDIR}/usr/share/metainfo/io.github.crnisamuraj.AiUsageTray.appdata.xml"

URUNTIME_NAME="uruntime-appimage-squashfs-lite-${ARCH}"
URUNTIME_BIN="${URUNTIME_CACHE}/${URUNTIME_NAME}-${URUNTIME_VERSION}"
if [[ ! -x "${URUNTIME_BIN}" ]]; then
  URUNTIME_URL="https://github.com/VHSgunzo/uruntime/releases/download/${URUNTIME_VERSION}/${URUNTIME_NAME}"
  echo "==> Downloading ${URUNTIME_URL}"
  curl -fSL --retry 3 --retry-delay 2 -o "${URUNTIME_BIN}.tmp" "${URUNTIME_URL}"
  chmod 0755 "${URUNTIME_BIN}.tmp"
  mv "${URUNTIME_BIN}.tmp" "${URUNTIME_BIN}"
fi

URUNTIME_WORK="${WORK_DIR}/uruntime"
cp "${URUNTIME_BIN}" "${URUNTIME_WORK}"
if [[ "${UPDATE_INFO}" != "none" ]]; then
  echo "==> Embedding update info: ${UPDATE_INFO}"
  (
    cd "${REPO_ROOT}"
    go run "${SCRIPT_DIR}/addupdinfo.go" "${URUNTIME_WORK}" "${UPDATE_INFO}"
  )
fi

SQUASHFS="${WORK_DIR}/app.squashfs"
echo "==> Packing SquashFS AppDir"
if ! mksquashfs "${APPDIR}" "${SQUASHFS}" -root-owned -noappend -comp zstd -Xcompression-level 19 -b 1M >/dev/null; then
  echo "==> zstd unsupported by mksquashfs; falling back to gzip"
  mksquashfs "${APPDIR}" "${SQUASHFS}" -root-owned -noappend -comp gzip -b 1M >/dev/null
fi

FILENAME="ai-usage-tray-${VERSION}-${ARCH}.AppImage"
OUT_APPIMAGE="${OUT_DIR}/${FILENAME}"
cat "${URUNTIME_WORK}" "${SQUASHFS}" > "${OUT_APPIMAGE}"
chmod 0755 "${OUT_APPIMAGE}"

(
  cd "${OUT_DIR}"
  sha256sum "${FILENAME}" > "${FILENAME}.sha256"
  if command -v zsyncmake >/dev/null 2>&1; then
    zsyncmake -u "${FILENAME}" -o "${FILENAME}.zsync" "${FILENAME}" >/dev/null
    echo "==> Generated ${OUT_DIR}/${FILENAME}.zsync"
  fi
)

echo "==> Built ${OUT_APPIMAGE}"
echo "==> Checksum ${OUT_APPIMAGE}.sha256"
