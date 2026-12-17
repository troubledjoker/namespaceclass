#!/usr/bin/env bash
# Bootstrap the local dev environment: tools + kind cluster.
# Safe to re-run: skips anything that already exists.
set -euo pipefail

CLUSTER_NAME="${CLUSTER_NAME:-akuity}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
KIND_CONFIG="${SCRIPT_DIR}/kind-config.yaml"

# 1. Tools (macOS / Homebrew). Docker Desktop is installed separately.
for tool in go kubectl kind kubebuilder helm; do
  if command -v "$tool" >/dev/null 2>&1; then
    echo "✓ $tool"
  else
    echo "→ installing $tool"
    brew install "$tool"
  fi
done

# 2. Docker must be up (kind runs nodes as containers).
if ! docker info >/dev/null 2>&1; then
  echo "✗ Docker is not responding. Start or restart Docker Desktop, then re-run." >&2
  exit 1
fi
echo "✓ docker"

# 3. Cluster.
if kind get clusters 2>/dev/null | grep -qx "$CLUSTER_NAME"; then
  echo "✓ kind cluster '$CLUSTER_NAME' already exists"
else
  echo "→ creating kind cluster '$CLUSTER_NAME'"
  kind create cluster --name "$CLUSTER_NAME" --config "$KIND_CONFIG"
fi

kubectl config use-context "kind-${CLUSTER_NAME}" >/dev/null
kubectl get nodes
