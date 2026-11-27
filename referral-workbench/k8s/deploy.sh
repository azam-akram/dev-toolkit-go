#!/usr/bin/env bash
# Deploys Postgres, Redis and the application to the local kind cluster, in order. Run from the project folder in
# WSL/Linux, after `pnpm cluster:up` (cluster, image and mock platform).
# Safe to run again: it applies the same files and never overwrites the database password.
set -euo pipefail

KUBECTL=(kubectl --kubeconfig .local/kubeconfig --context kind-referral-workbench -n referral-workbench)
[ -f .local/image.txt ] || { echo "Run 'pnpm cluster:up' first (it writes .local/image.txt)." >&2; exit 1; }
IMAGE=$(cat .local/image.txt)

# 1. The database password: generated once, kept only in the cluster, never in the repository.
if ! "${KUBECTL[@]}" get secret workbench-db >/dev/null 2>&1; then
  "${KUBECTL[@]}" create secret generic workbench-db --from-literal=password="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
fi

# 2. Dependencies, then wait until Postgres accepts connections (the app migrates at startup and needs it).
"${KUBECTL[@]}" apply -f <(kubectl kustomize k8s/dependencies)
"${KUBECTL[@]}" rollout status statefulset/postgres --timeout=180s
"${KUBECTL[@]}" rollout status deployment/redis --timeout=120s

# 3. The application, with the image tag that scripts/cluster.sh built.
kubectl kustomize k8s/application | sed "s#referral-workbench:local#${IMAGE}#g" | "${KUBECTL[@]}" apply -f -
"${KUBECTL[@]}" rollout status deployment/referral-workbench --timeout=180s
"${KUBECTL[@]}" get pods,svc,pvc
