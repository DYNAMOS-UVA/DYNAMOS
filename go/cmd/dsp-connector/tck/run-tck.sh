#!/usr/bin/env bash
# Runs the Eclipse Dataspace Protocol TCK's Docker image against a locally
# running dsp-connector (go run -tags local . on :8090). See T1.3 (issue #21).
#
# Usage: ./run-tck.sh [path-to-log-file]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
LOG_FILE="${1:-$SCRIPT_DIR/last-run.log}"
# The DID of the dsp-connector under test. It must be in its DAT_AUDIENCE.
TCK_CONNECTOR_DID="${TCK_CONNECTOR_DID:-did:web:localhost%3A8090}"

if ! curl -sf http://localhost:8090/health > /dev/null; then
  echo "dsp-connector is not reachable on :8090 - start it first:" >&2
  echo "  (cd go/cmd/dsp-connector && go run -tags local .)" >&2
  echo "It needs TOKEN_ISSUER_* settings, DAT_AUDIENCE=${TCK_CONNECTOR_DID}" >&2
  echo "and DID_WEB_ALLOWED_HOSTS=localhost:9999," >&2
  echo "and the other DSP services need AUTH_*." >&2
  echo "See docs/development_guide/Auth/Operations.md (Run the DSP services without Kubernetes)." >&2
  exit 1
fi

# Make the TCK's identity for this run (gen_fixture.go): a new key, its DID
# document and a DAT for TCK_CONNECTOR_DID, in a temporary directory.
WORK_DIR="$(mktemp -d)"
FIXTURE_PID=""
trap 'if [ -n "$FIXTURE_PID" ]; then kill "$FIXTURE_PID" 2>/dev/null || true; fi; rm -rf "$WORK_DIR"' EXIT
DAT="$(cd "$SCRIPT_DIR" && go run gen_fixture.go -out "$WORK_DIR/fixture" -aud "$TCK_CONNECTOR_DID" -ttl 30m)"
sed "s|__TCK_DAT__|${DAT}|" "$SCRIPT_DIR/tck.properties" > "$WORK_DIR/tck.properties"

# Serve the fixture DID document locally so dsp-connector can resolve the
# DAT's signing DID (issue #56, dat_verification.go) during the run.
# dsp-connector's own resolution call runs from the host, not from inside
# the TCK's container, so plain localhost is reachable - no --add-host
# needed for this one.
python3 -m http.server 9999 --directory "$WORK_DIR/fixture" > /dev/null 2>&1 &
FIXTURE_PID=$!
sleep 0.5
if ! curl -sf http://localhost:9999/.well-known/did.json > /dev/null; then
  echo "Fixture DID document server failed to start on :9999" >&2
  exit 1
fi

docker run --rm --name dsp-tck \
  --add-host "host.docker.internal:host-gateway" \
  -p "8083:8083" \
  --mount "type=bind,source=$WORK_DIR/tck.properties,target=/etc/tck/config.properties" \
  eclipsedataspacetck/dsp-tck-runtime:latest \
  | tee "$LOG_FILE"

echo
echo "Full log written to $LOG_FILE"
echo "CAT group results:"
grep -E "^(CAT|MET|CN|TP)[:_]" "$LOG_FILE" || echo "  (no group-prefixed result lines found - inspect $LOG_FILE)"
