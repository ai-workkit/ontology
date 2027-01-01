#!/bin/sh
# 서비스로 도는 실행 파일을 만들어 이미지를 빌드함
# 사용: tools/image/build.sh <아키텍처,...> <docker buildx build 인자>...
#   예: tools/image/build.sh arm64 --load -t ontology:dev
set -eu
cd "$(dirname "$0")/../.."
archs=${1:?아키텍처가 필요함}
shift
rm -rf bin/image
platforms=
for arch in $(echo "$archs" | tr , ' '); do
  mkdir -p "bin/image/$arch"
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "bin/image/$arch/" \
    ./cmd/action-log ./cmd/api ./cmd/collector ./cmd/indexer ./cmd/retention
  platforms=$platforms${platforms:+,}linux/$arch
done
exec docker buildx build --platform "$platforms" --provenance=false "$@" .
