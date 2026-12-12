#!/usr/bin/env bash
#
# Build, push and roll out the HSA tracker on a single-node k3s cluster.
#
# Runs ON the node: images are built locally and pushed to a local registry,
# then the manifests are rendered with kustomize and applied.
#
#   deploy/k8s-update.sh                         base manifests (hsa.example.com)
#   deploy/k8s-update.sh --overlay ../my/overlay your hostnames and LAN rules
#   deploy/k8s-update.sh --skip-build            apply manifests only
#   deploy/k8s-update.sh frontend                only the frontend (also: api, worker)
#
# First time? Create the namespace and secret first: deploy/k8s/secrets.example.yaml.
#
set -euo pipefail

GREEN='\033[0;32m'; YELLOW='\033[1;33m'; RED='\033[0;31m'; BLUE='\033[0;34m'; NC='\033[0m'
info() { echo -e "${BLUE}$*${NC}"; }
ok()   { echo -e "${GREEN}$*${NC}"; }
warn() { echo -e "${YELLOW}$*${NC}"; }
err()  { echo -e "${RED}$*${NC}" >&2; }

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NS="hsa-app"
OVERLAY="$REPO/deploy/k8s/base"
REGISTRY="localhost:32000"
REBUILD=false
SKIP_BUILD=false
COMPONENTS=()

# k3s keeps its kubeconfig root-readable only.
KUBECTL="kubectl"
[[ -r /etc/rancher/k3s/k3s.yaml ]] || KUBECTL="sudo kubectl"

usage() { sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'; }

while [[ $# -gt 0 ]]; do
    case "$1" in
        --overlay) OVERLAY="$(cd "$2" && pwd)"; shift 2 ;;
        --registry) REGISTRY="$2"; shift 2 ;;
        --rebuild) REBUILD=true; shift ;;
        --skip-build) SKIP_BUILD=true; shift ;;
        -h|--help) usage; exit 0 ;;
        api|worker|frontend) COMPONENTS+=("$1"); shift ;;
        *) err "Unknown argument: $1"; usage; exit 1 ;;
    esac
done
[[ ${#COMPONENTS[@]} -gt 0 ]] || COMPONENTS=(api worker frontend)

if ! $KUBECTL get secret hsa-api-credentials -n "$NS" >/dev/null 2>&1; then
    err "Secret hsa-api-credentials is missing in namespace $NS."
    err "Create it first: deploy/k8s/secrets.example.yaml"
    exit 1
fi

build_and_push() {
    local context="$1" image="$REGISTRY/$2:latest" args=()
    $REBUILD && args+=(--no-cache)
    info "Building $image"
    docker build "${args[@]}" -t "$image" "$context"
    docker push "$image"
}

if ! $SKIP_BUILD; then
    for c in "${COMPONENTS[@]}"; do
        case "$c" in
            api)      build_and_push "$REPO/api-go" hsa-api ;;
            worker)   build_and_push "$REPO/service-ocr" hsa-worker ;;
            frontend) build_and_push "$REPO/frontend" hsa-frontend ;;
        esac
    done
fi

# An overlay usually lives outside this repo (it holds your hostnames), so
# kustomize must be allowed to load the base from here.
info "Applying $OVERLAY"
$KUBECTL kustomize --load-restrictor=LoadRestrictionsNone "$OVERLAY" | $KUBECTL apply -f -

# The tag is always :latest, so the manifests do not change between builds:
# a restart is what makes the pods pull the new image.
for c in "${COMPONENTS[@]}"; do
    info "Restarting $c"
    $KUBECTL rollout restart "deployment/$c" -n "$NS"
    $KUBECTL rollout status "deployment/$c" -n "$NS" --timeout=180s
done

ok "Deployed."
