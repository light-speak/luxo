#!/usr/bin/env bash
set -euo pipefail
base=790c845895713857b1bdd635a3f1763f309fe1aa
repository="$PWD"
directory="$repository/.github/diagnostics/pr83-envelope-profile"
evidence="$PWD/.tmp/pr83-envelope-evidence"
mkdir -p "$evidence"
test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
test "$(git rev-parse HEAD^)" = "$base"
test "$(go version)" = "go version go1.27.1 linux/amd64"
work=$(mktemp -d "$PWD/.tmp/ws-envelope-check.XXXXXXXX")
checkout="$work/source"
cleanup() {
  cd "$repository"
  git worktree remove --force "$checkout"
  rm -rf -- "$work"
}
git worktree add --detach "$checkout" "$base"
trap cleanup EXIT
cd "$checkout"
base64 -d "$directory/tests.patch.b64" | git apply --index
if go test ./scripts/benchplan -run '^TestAPIWebSocketJSONEnvelopeInventory$' -count=1 > "$evidence/regression-before.log" 2>&1; then
  echo "The new inventory regression unexpectedly passed before the profile was registered" >&2
  exit 1
fi
grep -q 'unknown isolated benchmark profile "api-websocket-json-envelope"' "$evidence/regression-before.log"
base64 -d "$directory/implementation.patch.b64" | git apply --index
source_tree=$(git write-tree)
test "$source_tree" = "9944c377ee15a619269d39c31c8dee3ab4479ba9"
git diff --cached --check
test -z "$(gofmt -l internal/benchlayout scripts/benchplan scripts/benchrun)"
go test -race ./internal/benchlayout ./scripts/benchplan ./scripts/benchrun | tee "$evidence/race.log"
go vet ./internal/benchlayout ./scripts/benchplan ./scripts/benchrun
go build -trimpath -o "$work/benchrun" ./scripts/benchrun
go build -trimpath -o "$work/benchplan" ./scripts/benchplan
sh scripts/setup-modules.sh "$PWD"
package=pkg/lux/api
broad=api-non-identity
profile=api-websocket-json-envelope
selected='^BenchmarkWSJSONEnvelopeUnicode$'
neighbors='^BenchmarkWSJSONEnvelopeUnicode$|^BenchmarkJSONRequestUnicode$'
bin="$work/bin"
"$work/benchrun" compile "$PWD" "$bin" "$package" > "$evidence/compile-stock.log" 2>&1
"$work/benchrun" run "$PWD" "$bin" "$package" -test.run '^$' -test.bench "$neighbors" -test.benchtime=1x -test.cpu 2 > "$evidence/stock.log"
"$work/benchrun" compile-performance "$PWD" "$bin" "$package" "$broad" > "$evidence/compile-broad.log" 2>&1
"$work/benchrun" run-performance "$PWD" "$bin" "$package" "$broad" -test.run '^$' -test.bench "$neighbors" -test.benchtime=1x -test.cpu 2 > "$evidence/broad.log"
"$work/benchplan" --verify-profile-inventory "$package" "$broad" "$evidence/stock.log" "$evidence/broad.log"
for arm in compile-performance-baseline compile-performance; do
  "$work/benchrun" "$arm" "$PWD" "$bin" "$package" "$profile" > "$evidence/$arm.log" 2>&1
  "$work/benchrun" run-performance "$PWD" "$bin" "$package" "$profile" -test.run '^$' -test.bench "$selected" -test.benchtime=1x -test.cpu 2 > "$evidence/$arm-inventory.log"
  "$work/benchplan" --verify-profile-inventory "$package" "$profile" "$evidence/stock.log" "$evidence/$arm-inventory.log"
done
test "$(git write-tree)" = "$source_tree"
printf 'productTree=%s\nactionHead=%s\nrun=%s\nattempt=%s\n' "$source_tree" "$GITHUB_SHA" "$GITHUB_RUN_ID" "$GITHUB_RUN_ATTEMPT" > "$evidence/source.txt"
(cd "$evidence" && sha256sum -- *.log source.txt > artifact-sha256.txt)
