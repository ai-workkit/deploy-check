#!/usr/bin/env bash
# 통과한 배포 확인의 제안이 승인을 거쳐 승격 커밋 하나가 되는지 확인한다. 범위는 README.md 「승인부터 승격까지」
# 사용법: local/e2e.sh [bot-guard 폴더]. 없으면 main을 임시 폴더에 받는다. 필요한 것: go, cargo, git
set -euo pipefail
cd "$(dirname "$0")/.."

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
guard=${1:-}
if [ -z "$guard" ]; then
  guard=$work/bot-guard
  git clone -q --depth 1 https://github.com/ai-workkit/bot-guard "$guard"
fi

go build -p 3 -o "$work/bin/deploycheck" ./cmd/deploycheck
export CARGO_INCREMENTAL=0 CARGO_TARGET_DIR=${CARGO_TARGET_DIR:-$work/target}
(cd "$guard" && cargo build -q -j 3 --locked --bin bot-guard)
cp "$CARGO_TARGET_DIR/debug/bot-guard" "$work/bin/"
cd local/e2e
E2E_BIN=$work/bin go test -count=1 -v ./...
