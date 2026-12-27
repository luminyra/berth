#!/bin/sh
# Use isle's pinned Docker fixture. No existing OpenSandbox server is contacted.
set -eu
cd "$(dirname "$0")/.."
runner="../isle/opensandbox/local.sh"
if [ ! -f "$runner" ]; then
    echo "Check out luminyra/isle alongside berth for its OpenSandbox fixture" >&2
    exit 1
fi
BERTH_TEST_HOST_IMAGE="berth-host:test-$(openssl rand -hex 8)"
export BERTH_TEST_HOST_IMAGE
docker build -f "deploy/host.Dockerfile" -t "$BERTH_TEST_HOST_IMAGE" "."
trap 'docker image rm "$BERTH_TEST_HOST_IMAGE" >/dev/null' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
unset ISLE_EXECD_IMAGE ISLE_PIDS_LIMIT ISLE_SERVER_LOG
export ISLE_EGRESS_MODE=dns+nft
sh "$runner" ./deploy/integration.sh go -timeout=120s -v -run '^TestOpenSandbox$'
