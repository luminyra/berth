#!/bin/sh
# Writes the local configuration that compose.yaml runs berth with, once:
# berth.local.toml, a copy of berth.toml with a fresh database password and
# fresh keys, and postgres-password, the same password for PostgreSQL. An
# existing berth.local.toml is kept; a new one stops make dev until its app
# is filled in.
set -eu

cd "$(dirname "$0")"
if [ -e berth.local.toml ]; then
    echo "deploy/berth.local.toml exists; keeping it"
    exit 0
fi

trap 'rm -f berth.local.toml.tmp' EXIT
password=$(openssl rand -hex 24)
keyring="1:$(openssl rand -base64 32)"
bridge=$(openssl rand -base64 32)
awk -v password="$password" -v keyring="$keyring" -v bridge="$bridge" '
/^\[/                                         { section = $1 }
section == "[database]" && /^password = ""/   { print "password = \"" password "\""; next }
section == "[secrets]" && /^keyring = ""/     { print "keyring = \"" keyring "\""; next }
section == "[secrets]" && /^bridge_key = ""/  { print "bridge_key = \"" bridge "\""; next }
{ print }
' berth.toml > berth.local.toml.tmp
printf '%s\n' "$password" > postgres-password
mv berth.local.toml.tmp berth.local.toml
echo "wrote deploy/berth.local.toml and deploy/postgres-password: fill in apps, then run make dev again" >&2
exit 1
