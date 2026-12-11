# Development

```sh
make build      # the reaper (linux/arm64), then bin/k8scmdr
make test       # go test ./...
make check      # fails if generated files are stale, then vets and tests
make docs       # regenerates docs/commands.md from the CLI's help
```

`docs/commands.md` is generated from each command's help text. A test fails
when it is stale, and when a command has no long help or no example, so
change the help in `cmd/k8scmdr/` and run `make docs`.

The ownership policy has a test against a real kube-apiserver. It runs
when `KUBEBUILDER_ASSETS` points at envtest's binaries:

```sh
export KUBEBUILDER_ASSETS=$(go run sigs.k8s.io/controller-runtime/tools/setup-envtest@latest use 1.34.x -p path)
go test ./internal/platform -run Ownership
```

## CI and releases

Every push to `main` and every pull request runs `.github/workflows/ci.yml`:

- **test:** generated files are current, `go vet`, `go test -race` with
  the envtest policy test and `terraform validate` switched on, and
  `make build`.
- **lint:** golangci-lint (`.golangci.yml`), `terraform fmt`, `helm lint`
  on every chart, and `goreleaser check`.

Pushing a tag such as `v0.1.0` runs `.github/workflows/release.yml`.
GoReleaser (`.goreleaser.yaml`) builds the reaper, then k8scmdr for macOS
and Linux on arm64 and amd64, with the tag as `k8scmdr version`, and
publishes the archives and checksums as a GitHub release.

```sh
git tag -a v0.1.0 -m "v0.1.0" && git push origin v0.1.0
```

## Layout

| Path | What |
|---|---|
| `api/v1alpha1/` | The spec types. Validation lives here as kubebuilder markers and CEL rules. |
| `config/crd/` | Generated CRDs, embedded into the binary. Do not edit. |
| `schemas/` | Generated JSON Schemas for editors. Do not edit. |
| `internal/spec/` | Parsing, defaulting and validation against the embedded CRDs. |
| `internal/cluster/` | Cluster lifecycle: state, Terraform, kubeconfigs, the API endpoint. |
| `internal/infra/tf/eks/` | The Terraform module, embedded into the binary. |
| `internal/platform/` | The platform layer: its chart, the gateway, CoreDNS, teardown. |
| `internal/core/` | The shared services and their tenants. |
| `internal/vpn/` | The WireGuard server's key, peers and configs. |
| `internal/project/` | Catalogues, chart fetching, values layering, offline render and the namespace check. |
| `internal/sandbox/` | A sandbox's lifecycle: tenants, images, install, record, ownership, status, logs, teardown. |
| `internal/build/` | Image builds for linux/arm64: ko, Docker or Apple `container`. |
| `internal/reaper/` | Finds and tears down expired sandboxes; `image/` carries the binary and its chart. |
| `internal/tui/` | The TUI (Bubble Tea v2, Bubbles, huh). It has its own types; `cmd/k8scmdr/tui.go` connects them to the rest. |
| `cmd/k8scmdr/` | The CLI. |
| `cmd/k8scmdr-reaper/` | The reaper's in-cluster binary. |

## Changing the spec

1. Edit the types in `api/v1alpha1/`.
2. Run `make generate` to regenerate the deepcopy code, CRDs and JSON Schemas.
3. Add a case to `internal/spec/spec_test.go` for any new rule.
4. Run `make check`.

`validate` applies defaults and checks each document against the same
schema and CEL rules as the CRDs. Unknown fields are errors, not silently
dropped.

## Editor autocomplete

`schemas/*.schema.json` are generated from the CRDs. VS Code with the YAML
extension maps them automatically through `.vscode/settings.json` for files
named `sandbox*.yaml`, `cluster*.yaml` and `project*.yaml`. Elsewhere, add a
modeline on the first line:

```yaml
# yaml-language-server: $schema=<path>/schemas/sandbox.schema.json
```

The API group `k8scmdr.dev` is a placeholder until a real domain is chosen.
