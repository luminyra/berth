#!/bin/sh
# Exercise the OAuth client against a throwaway authorization server.
set -eu
cd "$(dirname "$0")/.."
scratch=$(mktemp -d)
container=
cleanup(){
    if [ -n "$container" ]; then docker rm -f "$container" >/dev/null || true; fi
    rm -rf "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
export BERTH_TEST_DEX_PORT="$port"
cat >"$scratch/dex.yaml" <<YAML
issuer: http://127.0.0.1:$port
storage: {type: memory}
web: {http: "0.0.0.0:5556"}
oauth2:
  skipApprovalScreen: true
  pkce: {enforce: true, codeChallengeMethods: [S256]}
staticClients:
  - id: berth
    name: Berth
    public: true
    redirectURIs: ["http://127.0.0.1:9000/oauth/callback"]
enablePasswordDB: true
staticPasswords:
  - email: test@example.invalid
    username: tester
    userID: user-1
    hash: '\$2a\$10\$/me66RlEz6hagnqaFBPgf.VNVsxK/zm1i3fclRu6CkAqBzjYJvghe'
YAML
chmod 644 "$scratch/dex.yaml"
# Dex v2.43.1. Only the fixture above is visible to the container.
container=$(docker run -d --rm -p "127.0.0.1:$port:5556" \
    -v "$scratch/dex.yaml:/etc/dex/berth.yaml:ro" \
    ghcr.io/dexidp/dex@sha256:0881d3c9359b436d585b2061736ce271c100331e073be9178ef405ce5bf09557 \
    dex serve /etc/dex/berth.yaml)
tries=0
until curl -fs --max-time 3 "http://127.0.0.1:$port/.well-known/openid-configuration" >/dev/null; do
    tries=$((tries+1))
    if [ "$tries" -ge 15 ]; then echo "Dex did not start" >&2; exit 1; fi
    sleep 1
done
go test -tags=integration -count=1 -race -v -run '^TestDex$' ./internal/adapter/oauth
