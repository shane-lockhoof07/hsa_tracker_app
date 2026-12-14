#!/usr/bin/env bash
#
# Apply the HSA tracker's manifests on a single-node k3s cluster and run a
# released version of it. Nothing is built here: the images come from ghcr.io.
#
#   deploy/k8s-update.sh --version v1.2.0         install or move to a release
#   deploy/k8s-update.sh                          apply the manifests, keep the
#                                                 version that runs now
#   deploy/k8s-update.sh --overlay ../my/overlay  your hostname, storage and so on
#
# Check out the same version of this repo first (git checkout v1.2.0), so that
# the manifests fit. Moving to another version does not back up: see
# deploy/README.md.
#
# First time? Create the Secret: deploy/k8s/secrets.example.yaml.
#
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NS="hsa-app"
SECRETS=(hsa-api-credentials)
REGISTRY="ghcr.io/shane-lockhoof07"
IMAGES=(hsa-api hsa-worker hsa-frontend) # all at the same version
DEPLOYMENTS=(api worker frontend)
RELEASES="https://github.com/shane-lockhoof07/hsa_tracker_app/releases"
OVERLAY="$REPO/deploy/k8s/base"
VERSION=""

KUBECTL="${KUBECTL:-}"
if [[ -z "$KUBECTL" ]]; then
    KUBECTL="kubectl"
    [[ -r /etc/rancher/k3s/k3s.yaml ]] || KUBECTL="sudo kubectl"
fi

usage() { sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'; }

while [[ $# -gt 0 ]]; do
    case "$1" in
        --overlay) OVERLAY="$(cd "$2" && pwd)"; shift 2 ;;
        --version) VERSION="$2"; shift 2 ;;
        -h|--help) usage; exit 0 ;;
        *) echo "Unknown argument: $1" >&2; usage; exit 1 ;;
    esac
done
[[ -z "$VERSION" || "$VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] ||
    { echo "--version is like v1.2.0" >&2; exit 1; }

for s in "${SECRETS[@]}"; do
    if ! $KUBECTL get secret "$s" -n "$NS" >/dev/null 2>&1; then
        echo "Secret $s is missing in namespace $NS: see deploy/k8s/secrets.example.yaml" >&2
        exit 1
    fi
done

# What runs now, with its digest if it has one (an Update button puts it there).
running="$($KUBECTL get deployments,cronjobs -n "$NS" \
    -o 'jsonpath={range .items[*]}{range .spec.template.spec.containers[*]}{.image}{"\n"}{end}{range .spec.template.spec.initContainers[*]}{.image}{"\n"}{end}{range .spec.jobTemplate.spec.template.spec.containers[*]}{.image}{"\n"}{end}{end}' |
    { grep -F "$REGISTRY/" || true; } | sort -u)"
if [[ -z "$VERSION" ]]; then
    VERSION="$(sed -n 's/^[^@]*:\(v[^@]*\).*/\1/p' <<<"$running" | sort -u)"
    if [[ -z "$VERSION" ]]; then
        echo "No released version runs here yet: pass --version." >&2
        echo "Releases: $RELEASES" >&2
        exit 1
    elif [[ "$VERSION" == *$'\n'* ]]; then
        echo "Different versions run here ($(tr '\n' ' ' <<<"$VERSION")): pass --version." >&2
        exit 1
    fi
fi

echo "Applying $OVERLAY with $VERSION"
manifests="$($KUBECTL kustomize --load-restrictor=LoadRestrictionsNone "$OVERLAY")"
same=true
for name in "${IMAGES[@]}"; do
    image="$REGISTRY/$name:$VERSION"
    now="$(grep -E "^$image(@|\$)" <<<"$running" | tail -n 1 || true)"
    if [[ -n "$now" ]]; then image="$now"; else same=false; fi
    manifests="${manifests//"$REGISTRY/$name:latest"/$image}"
done
# Every one of them, or the containers would run different versions.
left="$(grep -F "image: $REGISTRY/" <<<"$manifests" | grep -vE ":$VERSION(@sha256:[0-9a-f]+)?\$" || true)"
if [[ -n "$left" ]]; then
    echo "The manifests name another version; leave the images at :latest there:" >&2
    echo "$left" >&2
    exit 1
fi
$KUBECTL apply -f - <<<"$manifests"
for d in "${DEPLOYMENTS[@]}"; do
    # The same image doesn't restart by itself, but a Secret may have changed.
    [[ "$same" == false ]] || $KUBECTL rollout restart "deployment/$d" -n "$NS"
done
for d in "${DEPLOYMENTS[@]}"; do
    $KUBECTL rollout status "deployment/$d" -n "$NS" --timeout=300s
done
echo "Deployed $VERSION"
