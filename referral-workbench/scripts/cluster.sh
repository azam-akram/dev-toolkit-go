#!/usr/bin/env bash
# Manages the local kind cluster. Needs Docker and kubectl. It uses the kind on your PATH, or downloads a pinned
# release into .local/bin. It writes its own kubeconfig under .local/, so your default kubectl context is never
# changed.
#
#   cluster.sh up        create the cluster, build and load the image, deploy the mock platform
#   cluster.sh image     rebuild the image and load it into the cluster
#   cluster.sh forward   serve the application on http://127.0.0.1:3120
#   cluster.sh down      delete the cluster and all its data
set -euo pipefail
cd "$(dirname "$0")/.."

CLUSTER=referral-workbench
NAMESPACE=referral-workbench
KUBECONFIG_FILE=.local/kubeconfig
KUBECTL=(kubectl --kubeconfig "$KUBECONFIG_FILE" --context "kind-$CLUSTER" -n "$NAMESPACE")
KIND_VERSION=v0.33.0
KIND=kind

fail() {
  echo "$*" >&2
  exit 1
}

require() {
  command -v "$1" >/dev/null || fail "$1 is not installed or not on your PATH."
}

# Sets KIND to a usable kind binary, downloading and checksum-verifying the official release if there is none.
ensure_kind() {
  command -v kind >/dev/null && return
  KIND=.local/bin/kind-$KIND_VERSION
  [ -x "$KIND" ] && return

  require curl
  local os arch url expected actual
  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) fail "Run this on Linux, macOS or WSL2." ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) fail "Unsupported CPU: $(uname -m). Install kind yourself." ;;
  esac
  url=https://github.com/kubernetes-sigs/kind/releases/download/$KIND_VERSION/kind-$os-$arch

  echo "Downloading kind $KIND_VERSION into .local/bin"
  mkdir -p .local/bin
  curl -fsSL "$url" -o "$KIND.download"
  expected=$(curl -fsSL "$url.sha256sum" | cut -d ' ' -f 1)
  if command -v sha256sum >/dev/null; then
    actual=$(sha256sum "$KIND.download" | cut -d ' ' -f 1)
  else
    actual=$(shasum -a 256 "$KIND.download" | cut -d ' ' -f 1)
  fi
  [ -n "$expected" ] && [ "$expected" = "$actual" ] || fail "The kind download does not match its checksum."
  chmod +x "$KIND.download"
  mv "$KIND.download" "$KIND"
}

# Stops early, with a clear message, when a tool is missing or Docker is not running.
preflight() {
  require docker
  require kubectl
  docker info >/dev/null 2>&1 || fail "Docker is not reachable. Start Docker (on WSL, enable its WSL integration)."
  ensure_kind
}

load_image() {
  local image
  image="referral-workbench:$(date +%Y%m%d%H%M%S)"
  docker build --tag "$image" .
  "$KIND" load docker-image "$image" --name "$CLUSTER"
  echo "$image" >.local/image.txt
}

up() {
  mkdir -p .local
  if "$KIND" get clusters | grep -qx "$CLUSTER"; then
    "$KIND" export kubeconfig --name "$CLUSTER" --kubeconfig "$KUBECONFIG_FILE"
  else
    "$KIND" create cluster --name "$CLUSTER" --config k8s/kind.yaml --kubeconfig "$KUBECONFIG_FILE" --wait 120s
  fi
  load_image
  "${KUBECTL[@]}" apply -f k8s/mockplatform/namespace.yaml
  sed "s#referral-workbench:local#$(cat .local/image.txt)#g" k8s/mockplatform/mockplatform.yaml |
    "${KUBECTL[@]}" apply -f -
  "${KUBECTL[@]}" rollout status deployment/mock-platform --timeout=180s
}

case "${1:-}" in
  up)
    preflight
    up
    ;;
  image)
    preflight
    load_image
    ;;
  forward) "${KUBECTL[@]}" port-forward --address 127.0.0.1 service/referral-workbench 3120:80 ;;
  down)
    preflight
    "$KIND" delete cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG_FILE"
    ;;
  *)
    echo "usage: $0 up|image|forward|down" >&2
    exit 2
    ;;
esac
