#!/usr/bin/env bash
set -euo pipefail

VERSION="${VERSION:-0.4.0}"
OUT_DIR="${OUT_DIR:-dist}"
COMMIT="$(git rev-parse --short HEAD 2>/dev/null || echo dev)"
BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w -X github.com/agy-quota/agy-quota/internal/version.Version=${VERSION} -X github.com/agy-quota/agy-quota/internal/version.Commit=${COMMIT} -X github.com/agy-quota/agy-quota/internal/version.BuildTime=${BUILD_TIME}"

TARGETS=(
  "windows/amd64/.exe"
  "darwin/arm64/"
  "darwin/amd64/"
  "linux/amd64/"
  "linux/arm64/"
)

mkdir -p "${OUT_DIR}"

for item in "${TARGETS[@]}"; do
  IFS="/" read -r GOOS GOARCH EXT <<< "${item}"
  OUT_NAME="agy-quota-${GOOS}-${GOARCH}${EXT}"
  OUT_PATH="${OUT_DIR}/${OUT_NAME}"
  echo "编译 ${OUT_NAME} ..."
  CGO_ENABLED=0 GOOS="${GOOS}" GOARCH="${GOARCH}" \
    go build -trimpath -ldflags "${LDFLAGS}" -o "${OUT_PATH}" ./cmd/agy-quota
  ls -lh "${OUT_PATH}"
done

echo "全部 5 个平台二进制构建完成，输出目录：${OUT_DIR}"
