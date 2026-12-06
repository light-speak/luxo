#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
export GOWORK=off
profile=stock
image=luxo-benchmark:local
stock_image=luxo-benchmark:go-http2-stock
if (( $# > 0 )); then
  case "$1" in
    --go-http2=recycle|--go-http2=coalesce|--go-http2=credit|--go-http2=optimized)
      profile="${1#--go-http2=}"
      image="luxo-benchmark:go-http2-$profile"
      shift
      ;;
  esac
fi
if (( $# > 0 )); then
  echo "usage: bash build.sh [--go-http2=recycle|coalesce|credit|optimized]" >&2
  exit 2
fi
release_manifest=../../release-source.json
release_stage=false
if [[ -f "$release_manifest" ]]; then
  release_stage=true
  local_git_variables=$(git rev-parse --local-env-vars)
  while IFS= read -r variable; do unset "$variable"; done <<< "$local_git_variables"
  export GIT_NO_REPLACE_OBJECTS=1 GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
  release_commit=$(python3 stage_release.py --check)
fi
artifact=$(mktemp -d ../../.tmp/compare-build.XXXXXX)
if [[ $release_stage == true ]]; then
  cp "$release_manifest" "$artifact/release-source.json"
  release_id=${artifact##*.}
  image="luxo-benchmark:release-$release_id-$profile"
  stock_image="luxo-benchmark:release-$release_id-stock"
fi
architecture=$(docker info --format '{{.Architecture}}')
case "$architecture" in
  aarch64|arm64) target_arch=arm64 ;;
  x86_64|amd64) target_arch=amd64 ;;
  *) echo "unsupported Docker architecture: $architecture" >&2; exit 1 ;;
esac
go version > "$artifact/toolchain.txt"
go env GOFLAGS > "$artifact/build-flags.txt"
go list -m all > "$artifact/modules.txt"
if [[ $release_stage == true ]]; then
  printf '%s\n' "$release_commit" > "$artifact/core-revision.txt"
else
  git -C ../../luxo rev-parse HEAD > "$artifact/core-revision.txt"
fi
rg --files ../../luxo/go.mod ../../luxo/go.sum ../../luxo/pkg ../../luxo/internal . -g '*.go' -g go.mod -g go.sum -g '*.luxo' -g '*.proto' -g Dockerfile -g '*.sh' -g 'gohttp2/*.py' -g 'gohttp2/*.patch' -g 'gohttp2/sources.json' |
  LC_ALL=C sort | while IFS= read -r source_file; do shasum -a 256 "$source_file"; done > "$artifact/source-before.sha256"
build_linux() {
  local binary="$1"
  shift
  # release-source.json records the actual source. The enclosing checkout can
  # belong to a different repository or commit.
  CGO_ENABLED=0 GOOS=linux GOARCH="$target_arch" go build -p 2 -trimpath -buildvcs=false -o "$artifact/$binary" "$@" "./cmd/$binary"
  go version -m "$artifact/$binary" > "$artifact/$binary-build.txt"
}
build_linux server
build_linux client
if [[ $profile != stock ]]; then
  mv "$artifact/client" "$artifact/client-stock"
  mv "$artifact/client-build.txt" "$artifact/client-stock-build.txt"
  python3 gohttp2/prepare.py "$profile" "$artifact/go-http2"
  build_linux client -overlay "$artifact/go-http2/overlay.json" -ldflags "-X main.goHTTP2ClientProfile=$profile"
fi
go build -p 2 -trimpath -buildvcs=false -o "$artifact/runner" ./cmd/runner
shasum -a 256 "$artifact/server" "$artifact/client" "$artifact/runner" > "$artifact/binaries.sha256"
if [[ $profile != stock ]]; then
  shasum -a 256 "$artifact/client-stock" >> "$artifact/binaries.sha256"
fi
cp Dockerfile "$artifact/Dockerfile"
go run ./cmd/tlscert "$artifact"
shasum -a 256 "$artifact/server.crt" > "$artifact/tls-certificate.sha256"
docker build --network=none --pull=false -t "$image" "$artifact" > "$artifact/docker-build.log" 2>&1
docker image inspect "$image" > "$artifact/image.json"
if [[ $profile != stock ]]; then
  sed 's|^COPY client /client$|COPY client-stock /client|' "$artifact/Dockerfile" > "$artifact/Dockerfile.stock"
  docker build --network=none --pull=false -f "$artifact/Dockerfile.stock" -t "$stock_image" "$artifact" > "$artifact/docker-build-stock.log" 2>&1
  docker image inspect "$stock_image" > "$artifact/image-stock.json"
fi
rg --files ../../luxo/go.mod ../../luxo/go.sum ../../luxo/pkg ../../luxo/internal . -g '*.go' -g go.mod -g go.sum -g '*.luxo' -g '*.proto' -g Dockerfile -g '*.sh' -g 'gohttp2/*.py' -g 'gohttp2/*.patch' -g 'gohttp2/sources.json' |
  LC_ALL=C sort | while IFS= read -r source_file; do shasum -a 256 "$source_file"; done > "$artifact/source-after.sha256"
diff -u "$artifact/source-before.sha256" "$artifact/source-after.sha256" > "$artifact/source.diff"
if [[ $release_stage == true ]]; then
  cmp "$release_manifest" "$artifact/release-source.json"
  [[ $(python3 stage_release.py --check) == "$release_commit" ]]
fi
echo "Prepared artifacts: $artifact"
