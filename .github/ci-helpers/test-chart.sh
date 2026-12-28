#!/usr/bin/env bash
# Render-contract tests for the homelab-alm Helm chart.
set -euo pipefail

chart="${1:-deployment/helm}"
tmpdir="$(mktemp -d)"
trap 'rm -rf "$tmpdir"' EXIT

render() {
  local out="$1"
  shift
  helm template test "$chart" --namespace test-ns "$@" > "$out"
}

fail() { echo "chart test failed: $*" >&2; exit 1; }

# Default: resources use .Release.Namespace, VSS and Deployment share one Secret name.
render "$tmpdir/default.yaml"
grep -q '^  namespace: test-ns$' "$tmpdir/default.yaml" || fail "default namespace is not test-ns"
grep -A2 -- '- secretRef:' "$tmpdir/default.yaml" | grep -q 'name: test' || fail "deployment secretRef is not the release Secret"
grep -A4 'destination:' "$tmpdir/default.yaml" | grep -q 'name: test' || fail "VaultStaticSecret destination mismatch"
grep -q 'name: vaultstaticsecret-test' "$tmpdir/default.yaml" || fail "VaultStaticSecret missing in default mode"
grep -q 'privileged: false' "$tmpdir/default.yaml" || fail "privileged: false missing"

# Legacy namespace override still works.
render "$tmpdir/legacy-ns.yaml" --set namespace=core-services
grep -q '^  namespace: core-services$' "$tmpdir/legacy-ns.yaml" || fail "namespace override not honored"
grep -q 'name: test-core-services-role' "$tmpdir/legacy-ns.yaml" || fail "cluster role name is not namespace-qualified"

# Destination secret name must be shared by the VSS and the Deployment secretRef.
render "$tmpdir/custom-dest.yaml" --set vault.staticSecret.destinationSecretName=custom-secret
grep -A2 -- '- secretRef:' "$tmpdir/custom-dest.yaml" | grep -q 'name: custom-secret' || fail "deployment secretRef does not follow destinationSecretName"
grep -A4 'destination:' "$tmpdir/custom-dest.yaml" | grep -q 'name: custom-secret' || fail "VSS destination does not follow destinationSecretName"

# BYO Secret mode: no VaultStaticSecret and no overwrite of a pre-existing Secret.
render "$tmpdir/byo.yaml" --set vault.staticSecret.enabled=false --set vault.secretName=my-existing
grep -A2 -- '- secretRef:' "$tmpdir/byo.yaml" | grep -q 'name: my-existing' || fail "BYO secretRef missing"
if grep -q 'kind: VaultStaticSecret' "$tmpdir/byo.yaml"; then fail "BYO mode must not render VaultStaticSecret"; fi

# BYO mode without a secret name is rejected unless secretRef is explicitly disabled.
if helm template test "$chart" --namespace test-ns --set vault.staticSecret.enabled=false >/dev/null 2>&1; then
  fail "staticSecret.enabled=false without secretName must fail"
fi
if helm template test "$chart" --namespace test-ns --set vault.secretName=my-existing >/dev/null 2>&1; then
  fail "secretName with staticSecret.enabled=true must fail"
fi

# Explicit opt-out: no secretRef.
render "$tmpdir/no-secret.yaml" --set vault.staticSecret.enabled=false --set vault.secretRef.enabled=false
if grep -q -- '- secretRef:' "$tmpdir/no-secret.yaml"; then fail "secretRef should be omitted when secretRef.enabled=false"; fi

# Metrics disabled: no metrics container port and no metrics Service.
render "$tmpdir/no-metrics.yaml" --set metrics.enabled=false
if grep -q '^kind: Service$' "$tmpdir/no-metrics.yaml"; then fail "Service should not render when metrics are disabled"; fi
if grep -q 'name: metrics' "$tmpdir/no-metrics.yaml"; then fail "metrics port should not render when metrics are disabled"; fi

# Leader election and secure metrics RBAC.
render "$tmpdir/leader.yaml" --set leaderElection.enabled=true --set metrics.secure=true
grep -q -- '- --leader-elect' "$tmpdir/leader.yaml" || fail "leader election arg missing"
grep -q 'leases' "$tmpdir/leader.yaml" || fail "lease RBAC missing"
grep -q 'tokenreviews' "$tmpdir/leader.yaml" || fail "secure metrics TokenReview RBAC missing"
grep -q 'subjectaccessreviews' "$tmpdir/leader.yaml" || fail "secure metrics SAR RBAC missing"

echo "chart render tests passed"
