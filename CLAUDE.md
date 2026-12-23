# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Overview

This is a homelab Kubernetes cluster running on Talos Linux, managed via GitOps using Flux. The cluster is deployed on bare-metal hardware and uses Infrastructure as Code (IaC) practices with automated dependency updates via Renovate.

## Reference Repositories

When in doubt about patterns, structure, or best practices, reference these repos:
- https://github.com/buroa/k8s-gitops
- https://github.com/onedr0p/home-ops

This repo's structure is modeled after theirs, and they frequently stay up-to-date on patterns that get adopted here.

## Development Environment

All development tools and environment variables are managed via `mise`. The project uses `task` (Taskfile) for task automation.

### Setup

```bash
# Install tools via mise
mise install

# List available tasks
task --list

# Generate kubeconfig
task talos:kubeconfig
```

This project uses **bd (beads)** for issue tracking.
Run `bd prime` for workflow context, or install hooks (`bd hooks install`) for auto-injection.

**Quick reference:**
- `bd ready` - Find unblocked work
- `bd create "Title" --type task --priority 2` - Create issue
- `bd close <id>` - Complete work
- `bd sync` - Sync with git (run at session end)

For full workflow details: `bd prime`

### Environment Variables

The following environment variables are automatically set via mise:
- `KUBECONFIG`: Points to kubernetes/kubeconfig
- `TALOSCONFIG`: Points to talos/talosconfig
- `MINIJINJA_CONFIG_FILE`: Points to .minijinja.toml

Talos and Kubernetes upgrades are declarative, handled by **tuppr**: the target versions live in `kubernetes/apps/system-upgrade/tuppr/upgrades/{talos,kubernetes}.yaml`, and Renovate bumps them. To upgrade, change the version there rather than running the `talos:upgrade-*` tasks by hand. `task talos:upgrade-k8s` reads its target version from that same `kubernetes.yaml`.

## Common Development Tasks

### Bootstrap & Setup

```bash
# Bootstrap Talos cluster (first time setup)
task bootstrap:talos

# Bootstrap Kubernetes apps (requires ROOK_DISK variable)
task bootstrap:apps ROOK_DISK="<disk-model>"
```

### Talos Operations

```bash
# Apply config to a node
task talos:apply-node NODE=<node-name>

# Upgrade Talos on a node
task talos:upgrade-node NODE=<node-name>

# Upgrade Kubernetes across cluster
task talos:upgrade-k8s

# Reboot a node
task talos:reboot-node NODE=<node-name>
```

### Kubernetes Operations

```bash
# Mount a PVC for inspection
task kubernetes:browse-pvc NS=<namespace> CLAIM=<pvc-name>

# Open shell to a node
task kubernetes:node-shell NODE=<node-name>

# Sync all ExternalSecrets
task kubernetes:sync-secrets

# Clean up failed/pending/succeeded pods
task kubernetes:cleanse-pods
```

### Volsync (Backup/Restore)

```bash
# Snapshot an app
task volsync:snapshot NS=<namespace> APP=<app-name>

# Restore an app from previous snapshot
task volsync:restore NS=<namespace> APP=<app-name> PREVIOUS=<snapshot-name>

# Suspend/resume Volsync
task volsync:state-suspend
task volsync:state-resume

# Unlock restic repos
task volsync:unlock
```

### Validation

CI (`.github/workflows/flux-check.yaml`) renders and diffs manifests with [flate](https://github.com/home-operations/flate) (installed via mise). Run the same check locally before pushing:

```bash
flate test helmrelease --path ./kubernetes --allow-missing-kinds Secret
flate test kustomization --path ./kubernetes --allow-missing-kinds Secret
```

`hk` runs the pre-commit hooks (`hk.pkl`). The only hook keeps Fission package literals in sync with their source (see below).

### OpenTofu (cloud resources)

Stacks live in `tofu/<stack>/` (`b2`, `cloudflare`, `hetzner`), with shared modules in `tofu/modules/`. Tasks wrap `fnox exec`, which injects the secrets, so run tofu through them and not directly:

```bash
task tofu:plan STACK=cloudflare
task tofu:apply STACK=cloudflare
task tofu:validate STACK=cloudflare
```

### Fission functions

Python functions live in `kubernetes/apps/fission/functions/<name>/` (`main.py` + `pyproject.toml`). Each `package.yaml` embeds the source as a zipped literal, so editing the `.py` file means regenerating that literal. The pre-commit hook does this automatically. To do it by hand:

```bash
task fission:new-function NAME=<name>   # scaffold
task fission:check NAME=<name>          # is the literal stale?
task fission:sync NAME=<name>           # update literal + rebuild on cluster
```

Builder and runtime images are in `containers/`, built by `container-build.yaml`.

## Architecture

### Directory Structure

```
kubernetes/
├── apps/           # Application deployments organized by namespace
├── bootstrap/      # Initial cluster bootstrap (helmfile + secrets)
├── components/     # Reusable kustomize components (volsync, cnpg-database, keda, vmrule, common)
└── flux/           # Core Flux GitOps configuration
tofu/               # OpenTofu stacks for cloud resources (Cloudflare, B2, Hetzner)
containers/         # Custom container images (Fission builder/runtime)
docs/runbooks/      # Operational runbooks for one-off procedures
```

### Components and postBuild substitution

Shared functionality is pulled into an app from its `ks.yaml`, through `spec.components` (e.g. `../../../../components/volsync`), and configured with `spec.postBuild.substitute`. Components read `${VAR:=default}` placeholders, so set only what differs from the defaults:
- `volsync`: `APP` (required), `VOLSYNC_CAPACITY` (5Gi), `VOLSYNC_STORAGECLASS` (ceph-block), `VOLSYNC_PUID`/`VOLSYNC_PGID` (568), …
- `cnpg-database`: `APP`, `CNPG_CLUSTER` (redspot), `OP_ITEM` (defaults to `APP`), `OP_USER`/`OP_PASS`

Read the component's YAML for the full list before adding one to an app.

### Talos Configuration

Talos machine configs are templated using Jinja2 (minijinja-cli) with 1Password secret injection:
- `talos/common.yaml.j2`: shared by every node. It uses Talos's one-document-per-setting format. The leading `version: v1alpha1` document holds only what has no document of its own yet
- `talos/<machine-type>/common.yaml.j2`: shared by the control plane or the workers
- `talos/<machine-type>/nodes/<node>.yaml`: one node. Not templated, so no secrets here
- `task talos:apply-node` patches them on top of each other in that order. A document merges into the earlier one with the same `kind` and `name`
- Never rename `key2` in `KubeEtcdEncryptionConfig`: every existing Secret in etcd is stored under that name
- Image contents (system extensions, kernel args): `talos/schematics/<node>.yaml`, falling back to `talos/schematics/<machine-type>.yaml`. `task talos:apply-node` resolves the file to a factory.talos.dev schematic ID and passes it to `talos/common.yaml.j2` as `schematic`
- Secrets referenced via `op://` format (1Password)

### GitOps with Flux

Flux monitors the `kubernetes/` directory and applies changes automatically:

1. **Entry point**: `kubernetes/flux/cluster/ks.yaml` defines two root Kustomizations:
   - `cluster-meta`: Flux repositories and meta configuration
   - `cluster-apps`: All application deployments

2. **Application structure**: Each app under `kubernetes/apps/<namespace>/<app>/` typically contains:
   - `ks.yaml`: Flux Kustomization defining dependencies
   - `app/`: HelmRelease or raw manifests
   - `config/`: Additional configuration

3. **Dependencies**: Apps declare dependencies via `spec.dependsOn` in their Kustomizations

4. **Cluster-level HelmRelease defaults**: `cluster-apps` includes a nested patch that injects install/upgrade/uninstall/maxHistory defaults into every child Kustomization's HelmReleases. Individual HelmReleases should only contain `interval`, `chart`/`chartRef`, `values`/`valuesFrom`, and `dependsOn` — override install/upgrade only when chart-specific (CRDs, disableHooks, extended timeout).

### Bootstrap Process

Initial cluster setup installs core components via helmfile in this order:
1. Cilium (CNI)
2. CoreDNS
3. Spegel (OCI registry mirror)
4. cert-manager
5. external-secrets
6. flux-operator
7. flux-instance

After bootstrap, Flux takes over and manages all subsequent deployments.

### Networking & Ingress

Three ingress methods are used:
- **lan**: Local network only, uses BGP-advertised VIPs with ExternalDNS for UniFi
- **tailscale**: Private access via Tailscale (`*.jptr.zebernst.dev`)
- **external**: Public access via Cloudflare Tunnel (cloudflared), with ExternalDNS managing CNAME records

### Storage

- **Rook/Ceph**: Hyper-converged block, file, and object storage
- **Synology NAS**: NFS storage via custom Synology CSI fork for Talos
- **Volsync**: PVC backup and restore to Backblaze B2

### Secrets Management

Secrets are managed via external-secrets using 1Password Connect. Never commit secrets directly.

## Tool Stack

Key tools installed via mise:
- `kubectl`, `k9s`, `kubecolor`: Kubernetes CLI
- `talosctl`: Talos Linux management
- `flux`: Flux CLI for GitOps
- `helm`, `helmfile`: Helm package management
- `cilium-cli`: Cilium networking debug
- `op` (1Password CLI): Secret injection
- `minijinja-cli`: Template rendering
- `task`: Task automation

Useful kubectl plugins (via krew/aqua):
- `kubectl-cnpg`: CloudNativePG management
- `kubectl-node-shell`: Node access
- `kubectl-view-secret`: Secret inspection
- `kubectl-browse-pvc`: PVC mounting
- `kubectl-rook-ceph`: Rook management

## YAML Conventions

### Gatus exposure tiers

Gatus runs as **two instances**, each with its own `gatus-sidecar`:
- Public (`kubernetes/apps/observability/gatus/external/`, Release `gatus-external`) discovers the `external` Gateway only. Published at `status.zebernst.dev` (+ companion `gatus-ext.jptr.zebernst.dev`). Never lists private inventory.
- Private (`kubernetes/apps/observability/gatus/private/`, Release `gatus`) discovers `lan` + `tailscale` Gateways plus opt-in cluster Services, plus buddy endpoints. Published only at `gatus.jptr.zebernst.dev` (tailnet).

Gateway annotations supply shared probe defaults (`client`, `conditions`). Per-route `gatus.home-operations.com/endpoint` sets Gatus fields (`name`, `group`, `ui`, `path`, … — see [Gatus endpoints](https://github.com/TwiN/gatus#endpoints)). **Group by Kubernetes namespace** on both instances; exposure tier is implied by which instance discovered the route (no `public`/`lan`/`private` groups).

| Tier | Instance | Resource | Group | DNS resolver |
|------|----------|----------|-------|--------------|
| **Public** | `gatus-external` | HTTPRoute → `external` Gateway | `<namespace>` | `1.1.1.1` (inherited from Gateway) |
| **LAN** | `gatus` | HTTPRoute → `lan` Gateway | `<namespace>` | `kube-dns` (inherited from Gateway) |
| **Private** | `gatus` | HTTPRoute → `tailscale` Gateway (`*.jptr`) | `<namespace>` | `dns-jptr` / `coredns-gateway` (inherited from Gateway) |
| **Cluster** | `gatus` | Service (opt-in) | `<namespace>` | in-cluster (auto `*.svc` URL) |
| **Buddy** | `gatus` | Static endpoints (`buddy.yaml`) | `buddy` | — |

Typical per-route annotation (app-template):

```yaml
gatus.home-operations.com/endpoint: |
  name: "{{ .Release.Name }}"
  group: "{{ .Release.Namespace }}"
  # path: /health   # optional probe path
  # ui:             # optional; see Gatus endpoint UI options
  #   hide-hostname: true
```

Cluster-tier Services require explicit opt-in:

```yaml
gatus.home-operations.com/enabled: "true"
gatus.home-operations.com/endpoint: |
  name: myapp
  group: "{{ .Release.Namespace }}"  # or hardcode the namespace
  # url: tcp://myapp.namespace.svc:8080  # optional override
```

### ks.yaml (Flux Kustomization)
- Schema comment (`kubernetes-schemas.pages.dev`) above `---` as first line
- YAML anchors `&app` and `&ns` on metadata name/namespace
- `retryInterval: 1m`, `timeout: 5m` always present
- Paths without `./` prefix: `path: kubernetes/apps/...`
- Use `healthCheckExprs` with CEL status expressions, not deprecated `healthChecks`

### helmrelease.yaml
- Schema comment above `---` (use `bjw-s/helm-charts` schema for app-template, `kubernetes-schemas.pages.dev` for standard charts)
- **No install/upgrade/uninstall/maxHistory blocks** unless chart-specific override needed (CRDs, disableHooks, extended timeout)
- Blank line before `values:` to visually separate spec from helm values

### kustomization.yaml
- Schema comment (`json.schemastore.org/kustomization`) above `---`
- `resources:` before generators/configurations

### Gotchas
- Flux cluster-level strategic merge patches override local HelmRelease values. If a local file has `retries: -1` but the cluster patch sets `retries: 3`, the patch wins. Don't leave dead config in local files.
- Schema URL must use `kubernetes-schemas.pages.dev` (not `cluster-schemas`, `datreeio`, or `fluxcd-community` variants)

## Cloud Dependencies

External services used:
- **1Password**: Secret storage (via external-secrets)
- **Cloudflare**: DNS and Cloudflare Tunnel
- **Backblaze B2**: S3-compatible backup storage
- **Pushover**: Alerting notifications
- **GitHub**: Repository and CI/CD
