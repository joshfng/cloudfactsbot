#!/usr/bin/env bash
# Removes everything demo/README.md creates, in ConfigHub and in the cluster.
# Neither Argo CD Application here prunes, so the cluster side is removed with
# kubectl after ConfigHub stops delivering it.
set -uo pipefail

# Stop delivering the Application: empty its unit, release, then delete it.
cub unit update --space dev-argo-apps cloudfacts-demo --patch --empty
cub release publish dev-argo-apps
cub unit delete --space dev-argo-apps cloudfacts-demo

kubectl delete application -n argocd cloudfacts-demo --ignore-not-found
kubectl delete namespace cloudfacts-demo --ignore-not-found

# The consumer space holds the cross-space link, so it goes first.
for unit in app-sa namespace; do
  cub unit update --space cloudfacts-demo "$unit" --patch --empty
done
cub release publish cloudfacts-demo
cub space delete --recursive cloudfacts-demo
cub space delete --recursive infra-facts-dev
