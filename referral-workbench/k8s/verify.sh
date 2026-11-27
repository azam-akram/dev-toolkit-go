#!/usr/bin/env bash
# Exercises the deployed application in the local kind cluster and prints what it observes. Run from the project folder
# in WSL/Linux after k8s/deploy.sh. It changes data (one review, one task) and deletes the Postgres and Redis Pods;
# it does not touch the mock platform. The rf-106 count reads 1 only on a freshly started mock platform;
# a second run adds one more task.
set -uo pipefail

K=(kubectl --kubeconfig .local/kubeconfig --context kind-referral-workbench -n referral-workbench)
C="Authorization: Bearer dev-riverside-coordinator"
V="Authorization: Bearer dev-riverside-viewer"
S="Authorization: Bearer dev-hillview-coordinator"

mapfile -t PODS < <("${K[@]}" get pods -l app=referral-workbench -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')
A=${PODS[0]}; B=${PODS[1]}
"${K[@]}" port-forward "pod/$A" 3201:3000 >/dev/null 2>&1 & PA=$!
"${K[@]}" port-forward "pod/$B" 3202:3000 >/dev/null 2>&1 & PB=$!
"${K[@]}" port-forward service/mock-platform 4010:4000 >/dev/null 2>&1 & PP=$!
trap 'kill $PA $PB $PP 2>/dev/null' EXIT
sleep 3
RA=localhost:3201; RB=localhost:3202
step() { printf '\n== %s\n' "$*"; }
cache() { curl -si -H "$C" "$1/api/referrals${2:-}" | tr -d '\r' | grep -i '^x-cache' ; }

step "replicas: A=$A  B=$B"
step "1. a review saved through replica A is read through replica B"
curl -s -X PUT -H "$C" -d '{"status":"in_progress","note":"saved via A"}' $RA/api/referrals/rf-101/review; echo
curl -s -H "$V" $RB/api/referrals/rf-101 | grep -o '"review":{[^}]*}'

step "2. the review survives deleting the Postgres Pod (same PVC)"
"${K[@]}" get pvc data-postgres-0 -o jsonpath='PVC before: {.metadata.uid}{"\n"}'
"${K[@]}" delete pod postgres-0 --wait=true
"${K[@]}" rollout status statefulset/postgres --timeout=180s
"${K[@]}" get pvc data-postgres-0 -o jsonpath='PVC after:  {.metadata.uid}{"\n"}'
sleep 3
curl -s -H "$V" $RB/api/referrals/rf-101 | grep -o '"review":{[^}]*}'

step "3. cache: miss, hit (also from the other replica), refreshed"
"${K[@]}" exec deploy/redis -- redis-cli flushall >/dev/null
echo "A first:    $(cache $RA)"; echo "A second:   $(cache $RA)"; echo "B (shared): $(cache $RB)"; echo "A refresh:  $(cache $RA '?refresh=true')"
"${K[@]}" exec deploy/redis -- redis-cli dbsize
"${K[@]}" exec deploy/redis -- redis-cli ttl worklist:riverside:v1

step "4. Redis loss and outage"
"${K[@]}" exec deploy/redis -- redis-cli flushall >/dev/null
echo "after flushall:      $(cache $RA)"
"${K[@]}" scale deploy/redis --replicas=0 >/dev/null; "${K[@]}" wait --for=delete pod -l app=redis --timeout=60s >/dev/null 2>&1
echo "Redis scaled to 0:   $(cache $RA)"
curl -s -o /dev/null -w "readyz during the outage: %{http_code}\n" $RA/readyz
curl -s -X PUT -H "$C" -d '{"status":"reviewed","note":"saved during the outage"}' -o /dev/null -w "review save during the outage: %{http_code}\n" $RA/api/referrals/rf-102/review
"${K[@]}" scale deploy/redis --replicas=1 >/dev/null; "${K[@]}" rollout status deploy/redis --timeout=120s >/dev/null
sleep 2
echo "Redis back:          $(cache $RA)  then  $(cache $RB)"
curl -s -H "$V" $RA/api/referrals/rf-102 | grep -o '"review":{[^}]*}'

step "5. a task confirmed through replica A is replayed through replica B (rf-106 loses its first answer)"
BODY='{"title":"Call the patient","note":"Confirm the date."}'
KEY="verify-$(date +%s)"
curl -s -w ' [%{http_code}]\n' -X POST -H "$C" -H "Idempotency-Key: $KEY" -d "$BODY" $RA/api/referrals/rf-106/tasks
curl -s -w ' [%{http_code}]\n' -X POST -H "$C" -H "Idempotency-Key: $KEY" -d "$BODY" $RB/api/referrals/rf-106/tasks
curl -s -w ' [%{http_code}]\n' -X POST -H "$C" -H "Idempotency-Key: $KEY" -d '{"title":"Other","note":"x"}' $RB/api/referrals/rf-106/tasks
curl -s -H "$C" http://127.0.0.1:4010/v1/tasks | grep -o '"referralId":"rf-106"' | wc -l | sed 's/^/tasks for rf-106 at the platform: /'

step "6. scope and roles through the Service"
curl -s -o /dev/null -w "hillview reads rf-101: %{http_code}\n" -H "$S" $RA/api/referrals/rf-101
curl -s -o /dev/null -w "viewer saves a review: %{http_code}\n" -X PUT -H "$V" -d '{"status":"reviewed","note":"x"}' $RA/api/referrals/rf-101/review
curl -s -o /dev/null -w "no credential: %{http_code}\n" $RA/api/session
