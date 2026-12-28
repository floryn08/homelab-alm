# Homelab ALM

Kubernetes operator that automates certificate and ingress creation by fetching domain configuration from Vault.

## What It Does

Creates **cert-manager Certificates** and **Traefik IngressRoutes** using domain names stored in HashiCorp Vault.

Instead of hardcoding domains everywhere, you store them once in Vault and reference them by key.

## Quick Start

### Prerequisites

- Kubernetes with the cert-manager and Traefik v3 CRDs installed
- HashiCorp Vault with KV v2 enabled and domain config at `kv/data/domains`
- ClusterIssuer named `ca-issuer` (or specify your own)
- Vault Secrets Operator with a `VaultAuth` in the install namespace if using the chart's default `VaultStaticSecret` (for a pre-created Secret set `vault.staticSecret.enabled=false` and `vault.secretName=<existing-secret>`)

### Install

```bash
helm install homelab-alm ./deployment/helm \
  --namespace homelab-alm-system \
  --create-namespace
```

By default the chart creates a `VaultStaticSecret` at `<namespace>/<release>` that writes the operator Secret (default: release name). The Deployment reads the same resolved Secret name, including when `vault.staticSecret.destinationSecretName` is set. For a pre-created Secret, set `vault.staticSecret.enabled=false` and `vault.secretName=<existing-secret>`; the chart rejects setting `vault.secretName` while `staticSecret.enabled=true` so it cannot overwrite an existing Secret. To inject the token another way, set `vault.secretRef.enabled=false` and use `vault.extraEnv`. The default image is defined in `deployment/helm/values.yaml`; override it with `--set image=...`.

### Configure Vault

```bash
vault kv put kv/domains \
  prodDomain=example.com \
  stagingDomain=staging.example.com
```

The operator needs `VAULT_ADDR` and a Vault token (`VAULT_TOKEN`). The chart injects `VAULT_ADDR` from `vault.addr` and the token from the referenced Secret.

### Chart configuration

Common values in `deployment/helm/values.yaml`:

| Value | Default | Purpose |
|-------|---------|---------|
| `namespace` | `""` | Deprecated; empty uses `.Release.Namespace` |
| `image` | `ghcr.io/floryn08/homelab-alm:1.5.34` | Operator image |
| `vault.addr` | `http://vault.core-services.svc:8200` | `VAULT_ADDR` value |
| `vault.secretName` | `""` | Existing Secret for BYO mode (requires `staticSecret.enabled=false`) |
| `vault.secretRef.enabled` | `true` | Mount the operator Secret via `envFrom` |
| `vault.configMapName` | release name | Existing ConfigMap instead of creating one |
| `vault.staticSecret.enabled` | `true` | Create a `VaultStaticSecret` resource |
| `vault.staticSecret.path` | `<namespace>/<release>` | Vault KV path for the Secret |
| `vault.staticSecret.vaultAuthRef` | `vaultauth-<namespace>` | VSO `VaultAuth` reference |
| `vault.staticSecret.destinationSecretName` | release name | Secret written by VSO; also consumed by the Deployment |
| `vault.extraEnv` | `[]` | Additional environment variables |
| `metrics.enabled` | `true` | Bind the metrics endpoint on `metrics.port` and render the Service |
| `metrics.secure` | `false` | HTTPS metrics; requires a serving cert and adds TokenReview/SAR RBAC |
| `leaderElection.enabled` | `false` | Enable leader election (adds lease RBAC) |
| `replicaCount` | `1` | Keep at 1 unless leader election is enabled |
| `resources` | requests 10m/32Mi, limits 200m/128Mi | Manager resources |

The Deployment runs as non-root with a read-only root filesystem, disabled privilege escalation, dropped capabilities and the `RuntimeDefault` seccomp profile by default; override `securityContext`/`containerSecurityContext` only if your cluster requires it.

**Upgrading from 1.5.34:** `namespace` now defaults to `""` (meaning `.Release.Namespace`) instead of `default`, and the `VaultStaticSecret` path follows `<namespace>/<release>`. If you relied on the old `default` namespace or path, set `namespace`/`vault.staticSecret.path` explicitly before upgrading, or apply the documented migration. `vault.secretName` now means a pre-existing Secret and requires `vault.staticSecret.enabled=false`; it is no longer used as the destination of a VaultStaticSecret.

## Usage

### Create a Certificate

```yaml
apiVersion: networking.alm.homelab/v1
kind: CertificateRequest
metadata:
  name: myapp-cert
spec:
  domainKey: prodDomain      # Looks up in Vault
  subdomain: myapp           # Creates myapp.example.com
  secretName: myapp-tls
  issuerName: ca-issuer      # Optional, defaults to ca-issuer
  issuerKind: ClusterIssuer  # Optional, defaults to ClusterIssuer
```

### Create an Ingress

```yaml
apiVersion: networking.alm.homelab/v1
kind: IngressRequest
metadata:
  name: myapp-ingress
spec:
  domainKey: prodDomain
  subdomain: myapp
  serviceName: myapp-service
  servicePort: "80"
  entrypoints: [websecure]
  tls:
    secretName: myapp-tls
```

## CRD Reference

### CertificateRequest

| Field | Required | Description |
|-------|----------|-------------|
| `domainKey` | Yes | Key to lookup in Vault |
| `subdomain` | No | Subdomain to prepend to domain |
| `secretName` | Yes | K8s secret name for certificate |
| `vaultPath` | No | Vault path (default: `kv/data/domains`) |
| `issuerName` | No | cert-manager issuer (default: `ca-issuer`) |
| `issuerKind` | No | `Issuer` or `ClusterIssuer` (default: `ClusterIssuer`) |

### IngressRequest

| Field | Required | Description |
|-------|----------|-------------|
| `domainKey` | Yes | Key to lookup in Vault |
| `subdomain` | Yes | Subdomain to prepend to domain |
| `serviceName` | Yes | Target Kubernetes service |
| `servicePort` | Yes | Target service port |
| `vaultPath` | No | Vault path (default: `kv/data/domains`) |
| `entrypoints` | No | Traefik entrypoints (default: `[web]`) |
| `tls.secretName` | No | TLS secret reference |
| `tls.certResolver` | No | Traefik cert resolver |
| `middlewares` | No | List of Traefik middlewares |

## Controller behavior

- Every request has a `Ready` condition with reason/message, `status.observedGeneration`, and a `Ready` boolean. `CertificateRequest` becomes Ready only when the generated cert-manager `Certificate` has its `Ready` condition set; `IngressRequest` becomes Ready when its `IngressRoute` is reconciled.
- Generated Certificate/IngressRoute resources are adopted only when controlled by the request; existing unrelated resources with the same name are not overwritten. Existing labels/annotations on owned children are preserved and unchanged specs are not rewritten.
- Vault reads are limited to `--allowed-vault-paths` (default `kv/data/domains`, comma-separated prefixes; env `ALM_ALLOWED_VAULT_PATHS`). Set this when you use custom `vaultPath` values. Vault requests time out after `--vault-request-timeout` (default 15s). Set `VAULT_TOKEN_FILE` to read/refresh the token from a file.
- Requests are re-reconciled every `--domain-refresh-interval` (default 1h) so Vault domain changes propagate without waiting for the default controller resync.
- Other flags: `--default-vault-path`, `--default-issuer-name`, `--default-issuer-kind`, `--default-entrypoint`.
- CRD upgrades: Helm does not upgrade files under `crds/` on `helm upgrade`; after upgrading from 1.5.34, apply `deployment/helm/crds/*.yaml` manually (or let Argo CD apply them) so the new `status.conditions`/`observedGeneration` schema is persisted.

## Development

```bash
# Generate manifests after changing CRDs
make manifests generate

# Run tests
make test

# Run locally (requires VAULT_ADDR and VAULT_TOKEN)
make run

# Build and deploy
make docker-build docker-push IMG=your-registry/homelab-alm:tag
make deploy IMG=your-registry/homelab-alm:tag
```

## Troubleshooting

**Operator not working?**
```bash
kubectl logs -n homelab-alm-system deployment/homelab-alm
```

**Domain not found?**
```bash
vault kv get kv/domains
```

**Certificate not issued?**
```bash
kubectl get certificate -A
kubectl describe certificaterequest <name>
```