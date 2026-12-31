#!/bin/sh
# 경보 규칙의 문법을 보고 울리는 사례와 울리지 않는 사례를 돌림. promtool이 없으면 bot-deploy와 같은 이미지로 돌림
set -eu
cd "$(dirname "$0")/../docs/alerts"
image=docker.io/prom/prometheus:v3.17.0@sha256:a6f2ddb4d32d78318cb4b13444db5bc15121785be19b74599ae1067a9a20761c
check='promtool check rules --lint=all --lint-fatal ontology.yaml && promtool test rules *_test.yaml'
if command -v promtool >/dev/null; then exec sh -c "$check"; fi
# 맥의 컨테이너 VM은 모든 폴더를 공유하지 않아 표준 입력으로 넘김
COPYFILE_DISABLE=1 tar -cf - ./*.yaml |
  docker run --rm -i --network none --entrypoint sh "$image" -c "mkdir /tmp/alerts && cd /tmp/alerts && tar -xf - && $check"
