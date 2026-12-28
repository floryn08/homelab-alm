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
- Vault Secrets Operator with a `VaultAuth` in the install namespace if using the chart's default `VaultStaticSecret` (or set `vault.staticSecret.enabled=false` and provide your own Secret)

### Install

```bash
helm install homelab-alm ./deployment/helm \
  --namespace homelab-alm-system \
  --create-namespace
```

By default the chart stores the operator's Vault token in the release namespace under `<namespace>/<release>` via a `VaultStaticSecret`; override `vault.staticSecret.path`, `vault.staticSecret.vaultAuthRef`, `vault.addr`, or bring your own Secret with `vault.secretName`. The default image is defined in `deployment/helm/values.yaml`; override it with `--set image=...`.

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
| `vault.secretName` | release name | Existing Secret containing `VAULT_TOKEN` |
| `vault.configMapName` | release name | Existing ConfigMap instead of creating one |
| `vault.staticSecret.enabled` | `true` | Create a `VaultStaticSecret` resource |
| `vault.staticSecret.path` | `<namespace>/<release>` | Vault KV path for the Secret |
| `vault.staticSecret.vaultAuthRef` | `vaultauth-<namespace>` | VSO `VaultAuth` reference |
| `vault.extraEnv` | `[]` | Additional environment variables |
| `metrics.enabled` | `true` | Bind the metrics endpoint on `metrics.port` |
| `metrics.secure` | `false` | HTTPS metrics (requires certificate/auth setup) |
| `leaderElection.enabled` | `false` | Enable leader election (adds lease RBAC) |
| `replicaCount` | `1` | Keep at 1 unless leader election is enabled |
| `resources` | requests 10m/32Mi, limits 200m/128Mi | Manager resources |

The Deployment runs as non-root with a read-only root filesystem, disabled privilege escalation, dropped capabilities and the `RuntimeDefault` seccomp profile by default; override `securityContext`/`containerSecurityContext` only if your cluster requires it.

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