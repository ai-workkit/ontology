#!/usr/bin/env bash
# 두 아키텍처의 이미지를 만들어 든 파일과 사용자를 보고, 이 기계의 아키텍처로 실행 파일을 하나씩 띄워 봄. 발행하지 않음
# 필요한 것: docker, go, jq
set -euo pipefail
cd "$(dirname "$0")/../.."
image=ontology-image-check:$$
# 맥의 컨테이너 VM은 홈 폴더 밖의 임시 폴더를 보지 못해 저장소 안에 둠
mkdir -p bin
tmp=$(mktemp -d "$PWD/bin/image-check.XXXXXX")
app=
cleanup() {
  [ -z "$app" ] || docker rm -f "$app" >/dev/null 2>&1 || true
  docker image rm -f "$image-amd64" "$image-arm64" >/dev/null 2>&1 || true
  rm -rf "$tmp" bin/image
}
trap cleanup EXIT
fail() { echo "실패: $*" >&2; exit 1; }

for arch in amd64 arm64; do
  sh tools/image/build.sh "$arch" --load -q -t "$image-$arch" >/dev/null
  got=$(docker image inspect -f '{{.Architecture}} {{.Config.User}}' "$image-$arch")
  [ "$got" = "$arch 65532:65532" ] || fail "$arch: 아키텍처와 사용자가 $got"
  app=$(docker create --platform "linux/$arch" "$image-$arch" none)
  docker export "$app" | tar -tvf - | awk '/^-/ {print $NF}' >"$tmp/files"
  docker rm "$app" >/dev/null; app=
  # 기반 이미지의 파일은 하위 폴더에만 있음
  got=$(grep -E '^([^/]+|(definitions|migrations)/.+)$' "$tmp/files" | grep -vx .dockerenv | LC_ALL=C sort)
  want=$({ ls "bin/image/$arch"; find types links actions queries schema -type f | sed 's,^,definitions/,'; find migrations -type f; } | LC_ALL=C sort)
  [ "$got" = "$want" ] || { diff <(echo "$want") <(echo "$got") >&2 || true; fail "$arch: 이미지에 든 파일이 다름"; }
  ! grep -E '(^|/)(sh|bash|busybox)$' "$tmp/files" || fail "$arch: 셸이 있는 이미지"
  grep -qx etc/ssl/certs/ca-certificates.crt "$tmp/files" || fail "$arch: 시스템 인증서가 없음"
  echo "이미지: $arch"
done

native=$image-$(docker version --format '{{.Server.Arch}}')
run() { docker run --network none --read-only --cap-drop ALL --security-opt no-new-privileges "$@"; }

# refuses <종료 코드> <오류에 든 말> <명령>...: 설정 없이 띄우면 까닭을 적고 끝남
refuses() {
  local want=$1 text=$2 code=0 out
  shift 2
  out=$(run --rm "$native" "$@" 2>&1) || code=$?
  [[ $code = "$want" && $out = *"$text"* ]] || fail "$*: 종료 코드 $code, $out"
  echo "설정 없음: $*"
}
refuses 2 'action-log verify' /action-log
refuses 2 'ACTION_LOG_WORM_BUCKET가 비어 있음' /action-log worker export
refuses 2 'ACTION_LOG_BODY_BUCKET가 비어 있음' /action-log worker backup
refuses 1 '가 비어 있음' /api
refuses 1 'GITHUB_APP_ID가 비어 있음' /collector
refuses 1 'ONTOLOGY_DATABASE_URL가 비어 있음' /collector reconcile
refuses 1 'OTLP_LISTEN_ADDRESS가 비어 있음' /collector botrun
refuses 1 'OPENSEARCH_URL' /indexer
refuses 1 'OPENSEARCH_URL' /indexer reindex
refuses 2 'retention worker' /retention

# 질의 API는 DB 없이도 뜸. 이미지에 든 정의를 이미지의 사용자로 읽는지 봄. 키는 테스트에 실린 값
cp authz/testdata/roles.json proposals/testdata/config.json "$tmp"
jq -r '.keys[0].public_key' authz/testdata/wltoken.vectors.json >"$tmp/bots.pem"
key=$(printf '0a%.0s' $(seq 32))
echo "$key" >"$tmp/approval"
echo "{\"approval\": [\"$key\"]}" >"$tmp/callers.json"
chmod -R a+rX "$tmp"
app=$(run -d -v "$tmp:/etc/ontology:ro" \
  -e ONTOLOGY_API_LISTEN_ADDRESS=127.0.0.1:8080 -e ONTOLOGY_API_DATABASE_URL=postgres://ontology_api@127.0.0.1:1/ontology \
  -e ONTOLOGY_SLACK_WORKSPACE=T0EXAMPLE -e ONTOLOGY_ROLES_FILE=/etc/ontology/roles.json \
  -e ONTOLOGY_CALLER_KEYS_FILE=/etc/ontology/callers.json -e ONTOLOGY_ACTION_CONFIG_FILE=/etc/ontology/config.json \
  -e ONTOLOGY_BOT_KEYS_FILE=/etc/ontology/bots.pem -e ONTOLOGY_APPROVAL_URL=http://127.0.0.1:1 \
  -e ONTOLOGY_APPROVAL_KEY_FILE=/etc/ontology/approval "$native" /api)
deadline=$((SECONDS + 30))
until docker logs "$app" 2>&1 | grep -q '"address":"127.0.0.1:8080"'; do
  [ "$SECONDS" -lt "$deadline" ] && [ "$(docker inspect -f '{{.State.Running}}' "$app")" = true ] ||
    { docker logs "$app" >&2; fail "/api가 뜨지 않음"; }
  sleep 0.3
done
docker stop -t 30 "$app" >/dev/null
code=$(docker inspect -f '{{.State.ExitCode}}' "$app")
[ "$code" = 0 ] || { docker logs "$app" >&2; fail "/api: SIGTERM 뒤 종료 코드 $code"; }
echo "뜨고 멈춤: /api"
echo "이미지 검사 통과"
