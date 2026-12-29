#!/usr/bin/env bash
# internal/pgtest가 고정한 커밋 뒤에 bot-deploy main의 sql/이 바뀌었으면 실패함
# 필요한 것: git, 네트워크
set -euo pipefail
cd "$(dirname "$0")/../.."

pin=$(sed -n 's/^[[:space:]]*botDeploy *= "github\.com\/ai-workkit\/bot-deploy@\([^"]*\)".*/\1/p' internal/pgtest/pgtest.go)
if ! [[ $pin =~ ^[0-9a-f]{40}$ ]]; then
  echo "internal/pgtest/pgtest.go의 botDeploy에서 고정 커밋을 읽지 못함: '$pin'" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git clone --quiet --bare --filter=blob:none "${BOT_DEPLOY_REPO:-https://github.com/ai-workkit/bot-deploy.git}" "$work/repo"
if ! git -C "$work/repo" merge-base --is-ancestor "$pin" HEAD; then
  echo "고정 커밋 ${pin}이 bot-deploy main에 없음" >&2
  exit 1
fi
changed=$(git -C "$work/repo" diff --name-only --no-renames "$pin" HEAD -- sql/)
if [ -n "$changed" ]; then
  echo "고정 커밋 ${pin} 뒤에 bot-deploy의 sql/이 바뀜. internal/pgtest/pgtest.go의 botDeploy를 올려야 함" >&2
  echo "$changed" >&2
  exit 1
fi
