#!/bin/sh
# Import one temporary realm for a confidential web client with PKCE.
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
export BERTH_TEST_KEYCLOAK_PORT="$port"
cat >"$scratch/berth-realm.json" <<'JSON'
{
  "realm": "berth",
  "enabled": true,
  "sslRequired": "none",
  "clients": [{
    "clientId": "berth",
    "secret": "fixture-client-secret",
    "enabled": true,
    "protocol": "openid-connect",
    "publicClient": false,
    "standardFlowEnabled": true,
    "redirectUris": ["http://127.0.0.1:9000/oauth/callback"],
    "attributes": {"pkce.code.challenge.method": "S256"}
  }],
  "users": [{
    "username": "tester",
    "enabled": true,
    "email": "test@example.invalid",
    "emailVerified": true,
    "firstName": "Test",
    "lastName": "User",
    "credentials": [{"type": "password", "value": "fixture-login", "temporary": false}]
  }]
}
JSON
chmod 644 "$scratch/berth-realm.json"
# Keycloak 26.4.7. Bind the temporary development server to loopback only.
container=$(docker run -d --rm -p "127.0.0.1:$port:8080" \
    -v "$scratch/berth-realm.json:/opt/keycloak/data/import/berth-realm.json:ro" \
    quay.io/keycloak/keycloak@sha256:9409c59bdfb65dbffa20b11e6f18b8abb9281d480c7ca402f51ed3d5977e6007 \
    start-dev --import-realm)
tries=0
until curl -fs --max-time 3 "http://127.0.0.1:$port/realms/berth/.well-known/openid-configuration" >/dev/null; do
    tries=$((tries+1))
    if [ "$tries" -ge 90 ]; then echo "Keycloak did not start" >&2; exit 1; fi
    sleep 1
done
go test -tags=integration -count=1 -race -v -run '^TestKeycloak$' ./internal/adapter/oauth
