#!/usr/bin/env sh
# Run the etcd integration tests against a throwaway etcd container.
#
#   sh scripts/test-etcd.sh
#
# Uses Docker; point ETCD_ENDPOINT at an existing etcd instead and run
#   go test -tags etcdtest ./internal/storage/etcd/
set -eu

endpoint=${ETCD_ENDPOINT:-127.0.0.1:2379}

if [ -z "${ETCD_ENDPOINT:-}" ]; then
  # MSYS/Git-Bash rewrites /usr/local/bin/etcd into a Windows path; on Linux
  # the variable is simply ignored.
  export MSYS_NO_PATHCONV=1
  docker rm -f territory-etcd >/dev/null 2>&1 || true
  docker run -d --rm --name territory-etcd -p 2379:2379 \
    quay.io/coreos/etcd:v3.5.17 \
    /usr/local/bin/etcd \
    --name etcd0 \
    --advertise-client-urls http://0.0.0.0:2379 \
    --listen-client-urls http://0.0.0.0:2379 >/dev/null
  trap 'docker rm -f territory-etcd >/dev/null 2>&1 || true' EXIT
fi

i=0
until ETCD_ENDPOINT="$endpoint" go test -tags etcdtest -count=1 -timeout 3m ./internal/storage/etcd/ >/dev/null 2>&1; do
  i=$((i + 1))
  if [ "$i" -ge 30 ]; then
    echo "etcd at $endpoint did not come up, or the tests fail; running verbose:" >&2
    ETCD_ENDPOINT="$endpoint" go test -tags etcdtest -count=1 -v -timeout 3m ./internal/storage/etcd/
    exit 1
  fi
  sleep 1
done
ETCD_ENDPOINT="$endpoint" go test -tags etcdtest -count=1 -v -timeout 3m ./internal/storage/etcd/
