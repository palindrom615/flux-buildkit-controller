# flux-buildkit-controller

A lightweight Kubernetes controller in the [Flux GitOps Toolkit](https://fluxcd.io/) ecosystem that watches Flux source artifacts (`GitRepository`, `OCIRepository`, `Bucket`) and builds + pushes container images directly through a remote [BuildKit](https://github.com/moby/buildkit) daemon (`buildkitd`).

No Docker-in-Docker, no per-build Jobs, no heavy CI server — just declarative `ImageBuild` CRDs that hand your Dockerfile and build context straight to `buildkitd`.

## How it works

```mermaid
flowchart LR
  Git["Git / OCI / Bucket"] --> Source["Flux source-controller"]
  Source -- "Artifact tarball" --> Ctrl["flux-buildkit-controller"]
  Ctrl -- "moby/buildkit gRPC (mTLS)" --> BK["buildkitd"]
  BK -- "Push OCI image" --> Reg["Container Registry"]
  Reg -- "Optional: Image Automation" --> FluxCD["Flux kustomize / helm"]
```

1. Flux `source-controller` fetches your repository and publishes a verified `.tar.gz` artifact.
2. `flux-buildkit-controller` watches `ImageBuild` resources and their referenced Flux sources (`GitRepository`, `OCIRepository`, `Bucket`).
3. When a new revision arrives (or `spec` changes, or `reconcile.fluxcd.io/requestedAt` is updated), the controller downloads & verifies the artifact digest, streams the build context and Dockerfile directly to `buildkitd` over gRPC (`dockerfile.v0`), and pushes the resulting image(s) to your registry.
4. Status is updated with `lastBuiltRevision`, `lastBuiltImage`, `lastBuiltDigest`, `lastBuiltTags`, and standard Kubernetes `Ready` conditions + events.

## Features

- **Flux-native sources**: Works with `GitRepository`, `OCIRepository`, and `Bucket` (`source.toolkit.fluxcd.io/v1`), with immediate reconciliation on source updates.
- **Native BuildKit Go client**: Connects directly to `buildkitd` (`tcp://` or `unix://`) with optional mTLS (`ca.crt`, `tls.crt`, `tls.key` via controller flags or per-resource `Secret`).
- **Registry authentication**: Uses standard `kubernetes.io/dockerconfigjson` Secrets via BuildKit session auth provider.
- **Templated OCI tags**: Render tags from Flux revisions (e.g. `{{ .ShortRevision }}`, `{{ .Branch }}`, `latest`).
- **Multi-arch, build args, targets & cache**: Supports `platforms`, `buildArgs`, `target`, and BuildKit `cache.from` / `cache.to`.
- **Idempotent & force-rebuildable**: Skips rebuilding when revision and generation haven't changed; supports `reconcile.fluxcd.io/requestedAt` to trigger a rebuild on demand.

## Installation

### Prerequisites

- A Kubernetes cluster with [Flux](https://fluxcd.io/flux/installation/) (`source-controller`) installed
- A reachable `buildkitd` daemon (e.g. deployed in-cluster in the `buildkit` namespace)

### Deploy with Kustomize

```bash
kubectl apply -k https://github.com/palindrom615/flux-buildkit-controller/config/default
```

Configure the controller's default `buildkitd` flags on the `flux-buildkit-controller` Deployment as needed:

| Flag | Description |
| --- | --- |
| `--buildkit-address` | Default `buildkitd` address (e.g. `tcp://buildkitd.buildkit.svc.cluster.local:1234`) |
| `--buildkit-server-name` | Optional TLS SNI server name for verifying `buildkitd` |
| `--buildkit-ca-cert` | Path to default CA certificate PEM |
| `--buildkit-client-cert` | Path to default client certificate PEM (mTLS) |
| `--buildkit-client-key` | Path to default client key PEM (mTLS) |
| `--requeue-dependency` | Requeue delay while waiting for a Flux source artifact (default `30s`) |

## Usage

Create a Flux `GitRepository` and an `ImageBuild`:

```yaml
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata:
  name: my-app
  namespace: flux-system
spec:
  interval: 1m
  url: https://github.com/example/my-app
  ref:
    branch: main
---
apiVersion: buildkit.contrib.fluxcd.io/v1alpha1
kind: ImageBuild
metadata:
  name: my-app
  namespace: flux-system
spec:
  interval: 10m
  timeout: 15m
  sourceRef:
    kind: GitRepository
    name: my-app
  context: "."
  dockerfile: "Dockerfile"
  platforms:
    - linux/amd64
  buildArgs:
    APP_ENV: production
  image: ghcr.io/example/my-app
  tags:
    - "{{ .ShortRevision }}"
    - "{{ .Branch }}"
  registryAuthSecretRef:
    name: ghcr-auth
  cache:
    from:
      - type=registry,ref=ghcr.io/example/my-app:buildcache
    to:
      - type=registry,ref=ghcr.io/example/my-app:buildcache,mode=max
  buildkit:
    address: tcp://buildkitd.buildkit.svc.cluster.local:1234
    tlsSecretRef:
      name: buildkit-client-tls
```

Inspect build status:

```bash
kubectl get imagebuilds -n flux-system
```

Force a rebuild (same annotation convention as Flux):

```bash
kubectl annotate --overwrite imagebuild/my-app -n flux-system \
  reconcile.fluxcd.io/requestedAt="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

### Tag template variables

| Variable | Example |
| --- | --- |
| `{{ .Revision }}` | `main@sha1:0123456789abcdef...` |
| `{{ .ShortRevision }}` | `0123456789ab` |
| `{{ .Branch }}` | `main` (sanitized for OCI tags) |
| `{{ .Name }}` | `ImageBuild` metadata.name |
| `{{ .Namespace }}` | `ImageBuild` metadata.namespace |

If `spec.tags` is omitted, it defaults to `["{{ .ShortRevision }}"]`.

## Pairing with Flux Image Automation

Because `flux-buildkit-controller` pushes standard OCI images to your registry, you can pair it directly with Flux's `ImageRepository`, `ImagePolicy`, and `ImageUpdateAutomation` controllers to complete the Git → BuildKit → Registry → GitOps deployment loop.

## Development

```bash
make test
make build
```

## License

Apache License 2.0 — see [LICENSE](LICENSE).
