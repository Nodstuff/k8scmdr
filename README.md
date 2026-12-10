# k8scmdr

Disposable Kubernetes sandboxes for any Helm chart.

Point k8scmdr at a chart and a checkout of your app. It builds your images,
deploys them into a fresh namespace on a shared cluster, and gives you an
HTTPS URL. Every sandbox has a lifetime, so it is deleted when nobody needs
it. Use it by hand from a terminal UI, or from CI to run each pull request
against its own environment.

```text
$ k8scmdr up --project myapp --source . --name pr-1234 --ttl 4h
→ namespace sbx-pr-1234
→ tenant pr-1234 on postgres, nats
→ building myapp from . (tag 3f2a9c1)
✓ pushed registry.dev.sbx.example.com/pr-1234/myapp:3f2a9c1
→ helm upgrade --install myapp (sbx-pr-1234), with its hooks
→ waiting up to 20m0s for its workloads
✓ myapp ready after 41s

✓ sandbox pr-1234 is up in sbx-pr-1234 (1m52s)
  https://pr-1234.dev.sbx.example.com
  deleted in 4h, at Thu 14:05, unless you deploy again or run `k8scmdr extend pr-1234`
```

> **Status:** early and moving fast. It runs on AWS EKS (arm64) from macOS
> or Linux. The spec is `v1alpha1` and may change.

## What you get

- **A cluster in one command.** `cluster up` makes a VPC and an EKS cluster
  with Terraform (embedded in the binary), then installs cert-manager with
  wildcard Let's Encrypt certificates, an in-cluster registry and a reaper
  that deletes expired sandboxes.
- **Any chart, no changes to it.** A *Project* in a catalogue repo describes
  how to run an app as a sandbox: its chart (or a kustomization), values,
  images and optional add-ons. k8scmdr checks the rendered chart can live in one namespace
  before installing anything.
- **Your branch, built and deployed.** Images build from your checkout for
  linux/arm64 with ko, Docker or Apple's `container`, and push to the
  cluster's own registry.
- **A gateway per cluster.** Sandboxes are served as
  `https://<name>.<cluster>.<zone>` through a Gateway API implementation:
  [Portus](https://github.com/Portus-Gateway/Portus) by default, or Envoy
  Gateway when a Project asks for it.
- **Private by default.** A WireGuard VPN, with DNS for the cluster's names,
  carries your traffic and the Kubernetes API. Once it works the API's
  public endpoint closes, and nothing is exposed to the internet but one
  UDP port.
- **Shared, not stepped on.** Several people and CI can share a cluster.
  Each sandbox belongs to whoever created it; only they or a cluster admin
  can change or delete it, and the cluster itself enforces that.
- **Shared services, one tenant each.** Optionally, a cluster runs
  Postgres, NATS and Dex once, and every sandbox gets its own database,
  account and OIDC client on them.

## Prerequisites

| You need | For |
|---|---|
| An AWS account you can create VPCs, EKS clusters and IAM roles in | the cluster. A dedicated dev account is best. |
| An S3 bucket | k8scmdr's state: each cluster's record and its Terraform state. |
| A public Route53 hosted zone, such as `sbx.example.com` | TLS certificates. Without it, sandboxes are plain HTTP. |
| `aws` CLI v2, logged in | kubeconfig tokens (`aws eks get-token`). |
| `terraform` ≥ 1.10 or `tofu` | `cluster up` and `cluster down`. |
| Go 1.26 | building k8scmdr. |
| The [WireGuard app](https://www.wireguard.com/install/) (macOS) or `wireguard-tools` (Linux) | the VPN. |
| `ko`, Docker with buildx, or Apple `container` | building your images. Only if you deploy from a checkout. |

## Install

From a release, for macOS or Linux on arm64 or amd64:

```sh
gh release download -R Nodstuff/k8scmdr -p "*$(uname -s | tr A-Z a-z)_$(uname -m | sed s/x86_64/amd64/ | sed s/aarch64/arm64/).tar.gz"
tar xzf k8scmdr_*.tar.gz k8scmdr && sudo mv k8scmdr /usr/local/bin/
```

Or from source:

```sh
git clone https://github.com/Nodstuff/k8scmdr && cd k8scmdr
make build                 # builds the in-cluster reaper too
cp bin/k8scmdr /usr/local/bin/
```

Use `make build`, not a plain `go build`: the binary carries the reaper that
`cluster up` installs.

## Quick start

**1. Tell k8scmdr where its state lives**, in `~/.config/k8scmdr/config.yaml`:

```yaml
state:
  bucket: my-k8scmdr-state      # an existing S3 bucket
  region: eu-west-2
awsProfile: my-sso-profile      # optional
catalogues:
  - ~/k8scmdr-catalogue         # where your Projects live; see step 5
```

**2. Describe a cluster.** Copy [`examples/cluster.yaml`](examples/cluster.yaml)
and set your account ID, region and DNS zone, and add `vpn: {}`:

```yaml
apiVersion: k8scmdr.dev/v1alpha1
kind: Cluster
metadata:
  name: dev
spec:
  provider: eks
  aws: { accountId: "123456789012", region: eu-west-2 }
  eks:
    version: "1.37"
    network: { create: true }
    nodeGroups:
      - { name: general, instanceTypes: [m8g.xlarge], min: 1, max: 6 }
  dns: { zone: sbx.example.com }
  vpn: {}
```

**3. Create it.** This takes about 15 minutes and costs money until you run
`cluster down`. It shows what it will create and asks first.

```sh
k8scmdr cluster up -f dev.yaml
```

**4. Join its VPN.** This adds your machine as a peer, sets up DNS for
`*.dev.sbx.example.com` (sudo asks once), opens the tunnel in the WireGuard
app and waits until the cluster answers through it. Then the API's public
endpoint closes.

```sh
k8scmdr vpn join dev
```

**5. Deploy something.** Put a Project in your catalogue. The example
deploys [podinfo](https://github.com/stefanprodan/podinfo) from its own
chart and images:

```sh
mkdir -p ~/k8scmdr-catalogue/projects/podinfo
cp examples/project.yaml ~/k8scmdr-catalogue/projects/podinfo/project.yaml
k8scmdr up --project podinfo
```

The first sandbox on a cluster installs its gateway (Portus unless the
Project names Envoy), so it takes a minute longer. `up` prints the URL.

**6. Look around.** `k8scmdr` with no arguments opens the TUI: every
sandbox on every cluster, its pods, logs and URL; `n` makes a new one.

```sh
k8scmdr                      # the TUI
k8scmdr ls                   # or the CLI: list, status, logs, extend, down
k8scmdr logs podinfo -f
```

**7. Clean up.** Sandboxes delete themselves when their lifetime (24h by
default) runs out. To remove things now:

```sh
k8scmdr down podinfo
k8scmdr cluster down dev     # everything Terraform made; keep the VPN up while it runs
```

## Deploying your own app

Write a Project for it in your catalogue: the chart (from git, an OCI
registry or a local directory; or a kustomization, from git or a local
directory), the values that make it a good sandbox, the images to build from a
checkout, and any add-ons. Then:

```sh
k8scmdr render --project myapp --all-addons      # check it offline first
k8scmdr up --project myapp --source ~/src/myapp --addon ui
k8scmdr deploy myapp                             # rebuild and redeploy after a change
```

[docs/projects.md](docs/projects.md) covers writing Projects, values
templates and the shared services.

## In CI

The CLI never prompts (`cluster up` and `cluster down` take `-y`), takes
its state bucket from the environment, and exits non-zero on failure. A
pull-request job needs three things from a cluster admin:

1. The job's IAM role in the cluster's `spec.access.roles`, so it can reach
   the API.
2. A VPN config for the job: `k8scmdr vpn invite dev ci --dns -o ci.conf`,
   stored as a CI secret.
3. The catalogue repo, readable by the job.

```yaml
# .github/workflows/sandbox.yaml
on: pull_request
jobs:
  sandbox:
    runs-on: ubuntu-24.04-arm          # images are linux/arm64
    permissions: { id-token: write, contents: read }
    env:
      K8SCMDR_STATE_BUCKET: my-k8scmdr-state
      K8SCMDR_STATE_REGION: eu-west-2
      NAME: pr-${{ github.event.number }}
    steps:
      - uses: actions/checkout@v4
      - uses: aws-actions/configure-aws-credentials@v4
        with: { role-to-assume: "arn:aws:iam::123456789012:role/github-ci", aws-region: eu-west-2 }
      - name: Join the cluster's VPN
        run: |
          sudo apt-get update && sudo apt-get install -y wireguard-tools resolvconf
          echo "$WG_CONF" > ci.conf && sudo wg-quick up ./ci.conf
        env: { WG_CONF: "${{ secrets.K8SCMDR_WG_CONF }}" }
      - name: Install k8scmdr
        run: |   # until there are releases: build it
          git clone --depth 1 https://github.com/Nodstuff/k8scmdr /tmp/k8scmdr
          make -C /tmp/k8scmdr build && sudo cp /tmp/k8scmdr/bin/k8scmdr /usr/local/bin/
      - run: k8scmdr cluster kubeconfig dev
      - run: >
          k8scmdr up -c dev --project myapp --source . --name "$NAME" --ttl 4h
          --catalogue https://github.com/org/k8scmdr-catalogue#main
      - run: ./test/e2e.sh "https://$NAME.dev.sbx.example.com"
      - if: always()
        run: k8scmdr down -c dev "$NAME"
```

The workflow is a starting point and has not run in CI yet.
[docs/sharing.md](docs/sharing.md) covers access and VPN configs in more
detail.

## Documentation

| | |
|---|---|
| [Clusters](docs/clusters.md) | Creating and destroying clusters, the platform layer, gateways, reaching a cluster without the VPN. |
| [VPN and sharing](docs/sharing.md) | The WireGuard VPN, the closed API endpoint, owners and admins, inviting people and CI. |
| [Projects](docs/projects.md) | Catalogues, writing a Project, values templates, shared services and tenants. |
| [Sandboxes](docs/sandboxes.md) | What `up` does step by step, lifetimes and the reaper, the TUI. |
| [Development](docs/development.md) | The code's layout, changing the spec, running the tests. |
| [Prior art](docs/research/) | Research behind the design. |

## The three kinds

| Kind | What it is |
|---|---|
| `Cluster` | Somewhere sandboxes run: an EKS cluster k8scmdr creates and destroys with Terraform. arm64 only. |
| `Project` | A saved, shareable recipe for one app: chart, images, add-ons, wiring to shared services. Lives in a catalogue. |
| `Sandbox` | One disposable environment: a Project or chart, a cluster, add-ons, images to build, a lifetime. Usually made from flags; a file is optional. |

`k8scmdr validate -f FILE` checks any of them against the schema. Editors
can autocomplete them from [`schemas/`](schemas/); see
[docs/development.md](docs/development.md).
