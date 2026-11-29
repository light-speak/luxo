#!/usr/bin/env bash
set -euo pipefail

source_tree=$1
scratch=$2
report=$3
role=$4
nats_name="luxo-prepared-${GITHUB_RUN_ID}-${GITHUB_RUN_ATTEMPT}-$role"
export GOTOOLCHAIN=local GOFLAGS= GOWORK=off
test "$(go env GOVERSION GOHOSTOS GOHOSTARCH CGO_ENABLED)" = $'go1.27.4\nlinux\namd64\n1'
test -n "$POSTGRES_ID"
test "$(id -u)" -ne 0

resources() {
    {
        docker container ls -aq --no-trunc | sed 's/^/container /'
        docker volume ls -q | sed 's/^/volume /'
        docker network ls -q --no-trunc | sed 's/^/network /'
    } | LC_ALL=C sort
}

postgres() {
    docker exec "$POSTGRES_ID" psql -X -U postgres -d luxo_test -v ON_ERROR_STOP=1 -Atc "$1"
}

pg_resources() {
    postgres "SELECT 'db ' || datname FROM pg_database UNION ALL SELECT 'role ' || rolname FROM pg_roles" | LC_ALL=C sort
}

cleanup() {
    local owned
    if [[ -s "$report/nats-id.txt" ]]; then
        owned=$(cat "$report/nats-id.txt")
        if docker container inspect "$owned" >/dev/null 2>&1; then
            test "$(docker container inspect --format '{{.Name}}' "$owned")" = "/$nats_name"
            docker logs "$owned" > "$report/nats.log" 2>&1 || true
            docker container rm --force --volumes "$owned" >/dev/null
        fi
    fi
    for attempt in {1..12}; do
        resources > "$report/docker-after.txt"
        cmp -s "$report/docker-before.txt" "$report/docker-after.txt" && break
        sleep 2
    done
    diff -u "$report/docker-before.txt" "$report/docker-after.txt" > "$report/docker-residue.diff"
    pg_resources > "$report/postgres-after.txt"
    diff -u "$report/postgres-before.txt" "$report/postgres-after.txt" > "$report/postgres-residue.diff"
    echo "Owned services and database fixtures checked" > "$report/cleanup.txt"
}

run_test() {
    local name=$1
    shift
    if ! go test -json "$@" > "$report/$name.jsonl" 2> "$report/$name.stderr"; then
        tail -40 "$report/$name.jsonl" >&2
        cat "$report/$name.stderr" >&2
        return 1
    fi
}

require_pass() {
    jq -es --arg test "$2" 'any(.[]; .Action == "pass" and .Test == $test)' "$report/$1.jsonl" >/dev/null
}

resources > "$report/docker-before.txt"
pg_resources > "$report/postgres-before.txt"
trap cleanup EXIT
version=$(postgres "SELECT current_setting('server_version_num')")
test "$version" -ge 170000
test "$version" -lt 180000
printf '%s\n' "$version" > "$report/postgres-version.txt"
docker run --detach --rm --name "$nats_name" \
    --publish 127.0.0.1:4222:4222 --publish 127.0.0.1:8222:8222 \
    nats:2-alpine -js -m 8222 > "$report/nats-id.txt"
curl --fail --silent --show-error --retry 20 --retry-all-errors --retry-delay 1 \
    --connect-timeout 2 --max-time 5 http://127.0.0.1:8222/healthz > "$report/nats-health.json"
curl --fail --silent --show-error --connect-timeout 2 --max-time 5 http://127.0.0.1:8222/jsz \
    | jq -e '.disabled != true and .config.max_memory > 0 and .config.max_storage > 0' > "$report/nats-jetstream.txt"

mkdir "$scratch/tmp" "$scratch/bin"
export TMPDIR="$scratch/tmp" GOTMPDIR="$scratch/tmp" GOBIN="$scratch/bin"
export PATH="$GOBIN:$PATH"
cd "$source_tree"
sh scripts/setup-modules.sh .
export GOWORK="$source_tree/go.work"
go env -json GOVERSION GOHOSTOS GOHOSTARCH GOOS GOARCH CGO_ENABLED GOWORK > "$report/go-env.json"
run_test root -p=1 -cover -coverprofile="$report/root.cover" -count=1 -timeout=75m ./pkg/...
go tool cover -func="$report/root.cover" > "$report/root-coverage.txt"
run_test focused -race -covermode=atomic -coverprofile="$report/focused.cover" -count=1 -timeout=15m \
    ./pkg/lux/schema ./pkg/lux/jsonutil ./pkg/lux/h2transport
for entry in TestLookupModelUsesPreparedType TestLookupModelPreservesModelPriorityAndStubMerging \
    TestPreparedSchemaConcurrentConversions TestJSONConversionPropagatesNestedFloatErrors TestParseFloat64; do
    require_pass focused "$entry"
done
if [[ "$role" == H ]]; then
    require_pass focused TestParseFloat64TextMatchesBytes
fi
go tool cover -func="$report/focused.cover" > "$report/focused-coverage.txt"
if ! {
    go vet ./pkg/... ./cmd/... ./cmd/luxo/... ./scripts/... ./internal/... \
        ./pkg/lux/pg/... ./pkg/lux/nats/... ./pkg/lux/cache/redis/... ./pkg/lux/storage/s3/... &&
    sh scripts/check-go.sh format pkg/ cmd/ scripts/ internal/ &&
    go install github.com/fzipp/gocyclo/cmd/gocyclo@v0.6.0 &&
    go version -m "$(command -v gocyclo)" &&
    sh scripts/check-go.sh complexity pkg/ cmd/ scripts/ internal/
} > "$report/static.log" 2>&1; then
    cat "$report/static.log" >&2
    exit 1
fi
