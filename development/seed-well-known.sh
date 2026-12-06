#!/bin/bash

# Seed the well-known modules into a Hades registry: googleapis, protovalidate
# and protoc-gen-validate. Each becomes a public module under an org of
# the same name as on buf.build, so a buf.yaml can depend on
# <registry>/bufbuild/protovalidate and so on.
#
# Run it once, as an operator. Running it again is safe: an existing org or
# module is kept, and pushing the same files makes no new commit.
#
# The four org names belong in server.reservedOwnerNames, so nobody else can
# take them. Only a user in opa.superAdmins may create a reserved org, so the
# token must belong to such a user.
#
# Where the files come from: `buf export` from buf.build at the pinned commits
# below, on the machine that runs this script. The Hades server never fetches
# anything. For a machine with no network, export the modules somewhere else
# first and point SEED_SOURCE_DIR at a directory holding <owner>/<module>/.
# Then this script makes no network call except to the registry.
#
# Environment:
#   HADES_REGISTRY   the host in module names, for example example.com. Required.
#   HADES_API_TOKEN  an API token of a superadmin, with the scopes module:* and
#                    org:*. Required. Never printed.
#   HADES_DOMAIN     where grpcurl reaches the API. Default localhost.
#   HADES_PORT       default 50051.
#   HADES_PLAINTEXT  default true.
#   SEED_SOURCE_DIR  optional, see above.
#   PIN_<OWNER>_<MODULE>  optional, another commit for one module, for example
#                    PIN_GRPC_GRPC=<commit>. Dashes become underscores.

set -euo pipefail

if [[ -z "${HADES_REGISTRY:-}" ]]; then
    echo "Error: HADES_REGISTRY is required, for example example.com." >&2
    exit 1
fi
if [[ -z "${HADES_API_TOKEN:-}" ]]; then
    echo "Error: HADES_API_TOKEN is required: an API token of a superadmin." >&2
    exit 1
fi

REGISTRY="$HADES_REGISTRY"
GRPC_SERVER="${HADES_DOMAIN:-localhost}:${HADES_PORT:-50051}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# Every upstream here is Apache-2.0, and buf export leaves the LICENSE out.
LICENSE_FILE="$SCRIPT_DIR/protos/googleapis/LICENSE"

GRPCURL_FLAGS=(-expand-headers -H 'Authorization: Bearer ${HADES_API_TOKEN}')
if [[ "${HADES_PLAINTEXT:-true}" == "true" ]]; then
    # Plaintext sends the token in the clear, so only to this machine.
    case "${HADES_DOMAIN:-localhost}" in
    localhost | 127.0.0.1 | ::1) ;;
    *)
        echo "Error: HADES_PLAINTEXT=true sends the token unencrypted. Use it only with a local HADES_DOMAIN, or set HADES_PLAINTEXT=false." >&2
        exit 1
        ;;
    esac
    GRPCURL_FLAGS+=(-plaintext)
fi

# Push order: a module comes after the modules it depends on.
# owner/module, upstream commit, deps inside this list.
MODULES=(
    "googleapis/googleapis 8ac61b9e502343289c8c42b17aa5b245"
    "bufbuild/protovalidate d39267d9df8f4053bbac6b956a23169f"
    "envoyproxy/protoc-gen-validate daf171c6cdb54629b5f51e345a79e4dd"
)
# grpc/grpc (d8fd832299d7464a9afbce089ddecd38, depends on googleapis) is not
# seeded yet. Its files are not in directories that match their packages, every
# lint preset checks that, and a push always runs lint.

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# call runs one RPC. AlreadyExists counts as success, so a re-run goes on.
call() {
    local method="$1" body="$2" out
    if out=$(grpcurl "${GRPCURL_FLAGS[@]}" -d "$body" "$GRPC_SERVER" "$method" 2>&1); then
        return 0
    fi
    if grep -q "AlreadyExists" <<<"$out"; then
        return 0
    fi
    echo "$out" >&2
    return 1
}

for entry in "${MODULES[@]}"; do
    read -r full commit deps <<<"$entry"
    owner="${full%%/*}"
    module="${full#*/}"
    pin_var="PIN_$(tr 'a-z-' 'A-Z_' <<<"${owner}_${module}")"
    commit="${!pin_var:-$commit}"
    dir="$WORK/$full"
    mkdir -p "$dir"

    if [[ -n "${SEED_SOURCE_DIR:-}" ]]; then
        if [[ ! -d "$SEED_SOURCE_DIR/$full" ]]; then
            echo "Error: $SEED_SOURCE_DIR/$full does not exist." >&2
            exit 1
        fi
        cp -R "$SEED_SOURCE_DIR/$full/." "$dir/"
    else
        buf export "buf.build/$full:$commit" --exclude-imports -o "$dir"
    fi
    # The export may carry its own config. Ours names this registry.
    rm -f "$dir/buf.yaml" "$dir/buf.lock"
    [[ -f "$dir/LICENSE" ]] || cp "$LICENSE_FILE" "$dir/LICENSE"

    {
        echo "version: v2"
        echo "modules:"
        echo "  - path: ."
        echo "    name: $REGISTRY/$full"
        if [[ -n "$deps" ]]; then
            echo "deps:"
            for d in $deps; do echo "  - $REGISTRY/$d"; done
        fi
    } >"$dir/buf.yaml"

    # The upstream files follow their own style, not ours, and a new pin may
    # change them in ways a consumer expects. So the push runs only the
    # MINIMAL lint rules and no breaking check.
    call hades.api.identity.v1.OrgService/CreateOrg \
        "{\"name\": \"$owner\", \"description\": \"Well-known modules from buf.build/$owner\"}" ||
        { echo "Error: could not create org $owner for $full." >&2; exit 1; }
    call hades.api.registry.v1.ModuleService/CreateModuleByName \
        "{\"owner\": \"$owner\", \"name\": \"$module\", \"visibility\": \"MODULE_VISIBILITY_PUBLIC\", \"description\": \"buf.build/$full at $commit\", \"lint_preset\": \"LINT_PRESET_MINIMAL\", \"breaking_enabled\": false}" ||
        { echo "Error: could not create module $full." >&2; exit 1; }

    # BUF_TOKEN=<token>@<host> gives the token to this registry only. It never
    # goes to buf.build and the user's ~/.netrc is not touched.
    export BUF_TOKEN="${HADES_API_TOKEN}@${REGISTRY}"
    (
        cd "$dir"
        if [[ -n "$deps" ]]; then
            buf dep update
        fi
        buf push
    ) >"$WORK/push.out" 2>&1 || { cat "$WORK/push.out" >&2; echo "Error: push of $full failed." >&2; exit 1; }
    unset BUF_TOKEN
    echo "$REGISTRY/$full: $(tail -n 1 "$WORK/push.out")"
done
