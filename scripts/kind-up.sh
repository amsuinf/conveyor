#!/usr/bin/env bash
# Stand up the whole thing on a local kind cluster: build both images, load
# them in, install the Argo Rollouts controller (so the gateway Rollout
# actually does something), then apply the dev overlay.
#
# This won't give you a real canary traffic split (no mesh on kind) but you'll
# see the Rollout object progress through its steps, which is the point.
set -euo pipefail

CLUSTER=conveyor
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

need() { command -v "$1" >/dev/null || { echo "missing: $1"; exit 1; }; }
need kind; need kubectl; need docker

echo "==> kind cluster"
kind get clusters | grep -q "^${CLUSTER}$" || kind create cluster --name "${CLUSTER}"

echo "==> build images"
docker build -t conveyor-gateway:dev   --build-arg SERVICE=gateway   -f "${ROOT}/docker/Dockerfile" "${ROOT}"
docker build -t conveyor-processor:dev --build-arg SERVICE=processor -f "${ROOT}/docker/Dockerfile" "${ROOT}"

echo "==> load images into kind"
kind load docker-image conveyor-gateway:dev   --name "${CLUSTER}"
kind load docker-image conveyor-processor:dev --name "${CLUSTER}"

echo "==> install Argo Rollouts controller"
kubectl create namespace argo-rollouts --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -n argo-rollouts -f https://github.com/argoproj/argo-rollouts/releases/latest/download/install.yaml

# The dev overlay pins image tag 'dev'; retag our local builds to match what
# kustomize emits (ghcr.io/asif/conveyor-*:dev). kind matches on the full ref.
docker tag conveyor-gateway:dev   ghcr.io/asif/conveyor-gateway:dev
docker tag conveyor-processor:dev ghcr.io/asif/conveyor-processor:dev
kind load docker-image ghcr.io/asif/conveyor-gateway:dev   --name "${CLUSTER}"
kind load docker-image ghcr.io/asif/conveyor-processor:dev --name "${CLUSTER}"

echo "==> apply dev overlay"
kubectl apply -k "${ROOT}/deploy/overlays/dev"

echo "==> wait for pods"
kubectl -n conveyor-dev wait --for=condition=ready pod -l app=processor --timeout=180s || true

cat <<EOF

Up. Poke it:
  kubectl -n conveyor-dev port-forward svc/gateway 8080:80
  curl -XPOST localhost:8080/orders -H 'content-type: application/json' -d '{"item":"widget","quantity":2}'

Watch the rollout:
  kubectl argo rollouts -n conveyor-dev get rollout gateway --watch

Tear down:
  kind delete cluster --name ${CLUSTER}
EOF
