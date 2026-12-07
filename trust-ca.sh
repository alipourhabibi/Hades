#!/usr/bin/env bash
# trust-ca.sh - one-time script to trust the Caddy local CA on this machine.
# Run once after `docker compose up -d` so curl, buf, and browsers trust the cert.

set -euo pipefail

COMPOSE_FILE="$(dirname "$0")/docker-compose.yml"
ROOT_CRT=/data/caddy/pki/authorities/local/root.crt

# Stop now if the compose file does not load, for example a missing ${VAR}.
# Otherwise the loop below waits 30 seconds for a container it cannot find.
if ! docker compose -f "$COMPOSE_FILE" config -q; then
  echo "Cannot load $COMPOSE_FILE. For the dev stack use development/trust-dev-ca.sh." >&2
  exit 1
fi

echo "Waiting for Caddy to generate its local CA..."
for i in $(seq 1 30); do
  if docker compose -f "$COMPOSE_FILE" exec -T caddy test -f "$ROOT_CRT" 2>/dev/null; then
    break
  fi
  sleep 1
done

# A new temp file, not a fixed /tmp path: under sudo a fixed path stays behind
# owned by root, and the next run cannot write it.
CA_CERT="$(mktemp "${TMPDIR:-/tmp}/hades-ca.XXXXXX")"
trap 'rm -f "$CA_CERT"' EXIT
docker compose -f "$COMPOSE_FILE" exec -T caddy cat "$ROOT_CRT" >"$CA_CERT" || true
if ! grep -q 'BEGIN CERTIFICATE' "$CA_CERT"; then
  echo "Caddy has no local CA at $ROOT_CRT. Is the caddy container running?" >&2
  exit 1
fi

echo "Trusting Hades CA..."

if [[ "$OSTYPE" == "darwin"* ]]; then
  sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain "$CA_CERT"
elif command -v update-ca-trust &>/dev/null; then
  sudo cp "$CA_CERT" /etc/ca-certificates/trust-source/anchors/hades-ca.crt
  sudo update-ca-trust
  sudo trust extract-compat
elif command -v update-ca-certificates &>/dev/null; then
  sudo cp "$CA_CERT" /usr/local/share/ca-certificates/hades-ca.crt
  sudo update-ca-certificates
else
  trap - EXIT
  echo "Unsupported OS - manually trust: $CA_CERT"
  exit 1
fi

echo "Done. Restart browser and buf CLI if needed."
