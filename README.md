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
  images and optional add-ons. k8scmdr checks the rendered chart can live in
  one namespace before installing anything.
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
  can change or delete it, and the cluster itself enforces that. An app
  deployed outside sandboxes can get a kubeconfig limited to its own
  namespaces.
- **Shared services, one tenant each.** Optionally, a cluster runs
  Postgres, NATS and Dex once, and every sandbox gets its own database,
  account and OIDC client on them.

## Two ways in

- **[Your own cluster](#quick-start-your-own-cluster):** you have an AWS
  account and want a cluster of your own. About 30 minutes, most of it
  waiting for EKS.
- **[A cluster someone else runs](#joining-a-cluster-someone-else-runs):**
  a colleague already has one. You need them to let you in, then about 5
  minutes.

## Prerequisites

| You need | For | Own cluster | Joining |
|---|---|:-:|:-:|
| The `aws` CLI v2, logged in to the account | kubeconfig tokens (`aws eks get-token`) and the state bucket | ✓ | ✓ |
| The [WireGuard app](https://www.wireguard.com/install/) (macOS) or `wireguard-tools` (Linux) | the VPN | ✓ | ✓ |
| An AWS account you can create VPCs, EKS clusters and IAM roles in | the cluster. A dedicated dev account is best. | ✓ | |
| An S3 bucket | k8scmdr's state: each cluster's record and its Terraform state | ✓ | |
| A public Route53 hosted zone in that account, such as `sbx.example.com` | TLS certificates. Without one, sandboxes are plain HTTP. | ✓ | |
| `terraform` ≥ 1.10 or `tofu` | `cluster up` and `cluster down` | ✓ | |
| `ko`, Docker with buildx, or Apple `container` | building your images, only if you deploy from a checkout | | |

## Install

Download the latest release for macOS or Linux, on arm64 or amd64:

```sh
# The latest version, such as 0.1.7, and this machine's OS and architecture.
VERSION=$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/Nodstuff/k8scmdr/releases/latest | sed 's|.*/v||')
OS=$(uname -s | tr A-Z a-z); ARCH=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')

# Download the archive, unpack the binary and put it on your PATH.
curl -fsSLO "https://github.com/Nodstuff/k8scmdr/releases/download/v$VERSION/k8scmdr_${VERSION}_${OS}_${ARCH}.tar.gz"
tar xzf "k8scmdr_${VERSION}_${OS}_${ARCH}.tar.gz" k8scmdr && sudo mv k8scmdr /usr/local/bin/

k8scmdr version   # prints the version you installed
```

Each release also has a `checksums.txt` with the SHA-256 of every archive.

Or build it from source, with Go 1.26:

```sh
git clone https://github.com/Nodstuff/k8scmdr && cd k8scmdr
make build                 # builds the in-cluster reaper, then bin/k8scmdr
sudo cp bin/k8scmdr /usr/local/bin/
```

Use `make build`, not a plain `go build`: the binary carries the reaper that
`cluster up` installs.

## Quick start: your own cluster

**1. Make a state bucket.** k8scmdr keeps each cluster's record and its
Terraform state in an S3 bucket you own. Any name works; keep it private.

```sh
aws s3 mb s3://my-k8scmdr-state --region eu-west-2     # create the bucket
aws s3api put-bucket-versioning --bucket my-k8scmdr-state \
  --versioning-configuration Status=Enabled            # keep old Terraform states
```

**2. Tell k8scmdr where it is**, in `~/.config/k8scmdr/config.yaml`:

```yaml
state:
  bucket: my-k8scmdr-state      # the bucket from step 1
  region: eu-west-2
awsProfile: my-sso-profile      # optional: the AWS profile to use
catalogues:
  - ~/k8scmdr-catalogue         # where your Projects live; see step 6
```

**3. Describe a cluster.** Save this as `dev.yaml`, with your account ID,
region and Route53 zone. [`examples/cluster.yaml`](examples/cluster.yaml)
shows the optional parts.

```yaml
apiVersion: k8scmdr.dev/v1alpha1
kind: Cluster
metadata:
  name: dev                     # sandboxes are https://<name>.dev.sbx.example.com
spec:
  provider: eks
  aws: { accountId: "123456789012", region: eu-west-2 }
  eks:
    version: "1.37"
    network: { create: true }
    nodeGroups:
      - { name: general, instanceTypes: [m8g.xlarge], min: 1, max: 6 }
  dns: { zone: sbx.example.com }
  vpn: {}                       # a WireGuard VPN; see step 5
```

```sh
k8scmdr validate -f dev.yaml    # checks it against the schema, offline
```

**4. Create it.** `cluster up` shows what it will create and asks first. It
takes about 15 minutes, and the cluster costs money until you run
`cluster down`.

```sh
k8scmdr cluster up -f dev.yaml
```

**5. Join its VPN.** This adds your machine as a peer, sends
`*.dev.sbx.example.com` to the tunnel's DNS (sudo asks once), opens the
tunnel in the WireGuard app and waits until the cluster answers through it.
Then the API's public endpoint closes: from now on, the cluster is reached
through the VPN.

```sh
k8scmdr vpn join dev
```

**6. Deploy something.** A Project is a recipe for one app, kept in a
catalogue: any directory or git repo laid out as
`projects/<name>/project.yaml`. The example deploys
[podinfo](https://github.com/stefanprodan/podinfo) from its own chart and
images:

```sh
mkdir -p ~/k8scmdr-catalogue/projects/podinfo                 # a catalogue with one Project
cp examples/project.yaml ~/k8scmdr-catalogue/projects/podinfo/project.yaml
k8scmdr up --project podinfo                                  # deploy it as a sandbox
```

The sandbox is named `<you>-podinfo`, such as `alice-podinfo`, and `up`
prints its URL. The first sandbox on a cluster also installs its gateway, so
it takes a minute longer.

**7. Look around.** `k8scmdr` with no arguments opens the TUI: every
sandbox on every cluster, its pods, logs and URL; `n` makes a new one.

```sh
k8scmdr                         # the TUI
k8scmdr ls                      # every sandbox you can see, with its state and expiry
k8scmdr status alice-podinfo    # its URLs, workloads, pods and warnings
k8scmdr logs alice-podinfo -f   # follow every container's logs
```

**8. Clean up.** Sandboxes delete themselves when their lifetime (24h by
default) runs out. To remove things now:

```sh
k8scmdr down alice-podinfo      # delete the sandbox
k8scmdr cluster down dev        # delete the cluster and everything Terraform made; keep the VPN up while it runs
```

To let other people in, see [Inviting people and CI](docs/sharing.md#inviting-people-and-ci).

## Joining a cluster someone else runs

Each step names who does it: **you**, or the cluster's **admin** (its owner,
or anyone in its `spec.admins`).

**1. Admin: let your AWS identity in.** Anyone using the IAM role that
created the cluster already has access. Any other role goes in the cluster's
spec; to let you change other people's sandboxes too, add your name to
`admins`. Then the admin applies it:

```yaml
spec:
  admins: [alice]                     # optional: your AWS session name, without any @domain
  access:
    roles:
      - arn:aws:iam::123456789012:role/AWSReservedSSO_Developer_0123456789abcdef
```

```sh
k8scmdr cluster up -f dev.yaml        # applies the change; takes a minute or two
```

**2. Admin: make you a VPN config**, and send it to you as a secret: it holds
your private key.

```sh
k8scmdr vpn invite dev alice          # writes alice.conf
```

**3. You: point k8scmdr at the same state bucket**, in
`~/.config/k8scmdr/config.yaml`. Ask the admin for the bucket's name and
region.

```yaml
state:
  bucket: their-k8scmdr-state
  region: eu-west-2
awsProfile: my-sso-profile            # optional: the AWS profile to use
catalogues:
  - https://github.com/org/k8scmdr-catalogue#main   # the team's Projects, if there is a shared catalogue
```

```sh
k8scmdr cluster ls                    # lists the clusters in that bucket: you have access
```

**4. You: connect.** `vpn join --config` installs the config where k8scmdr
looks for it, sends the cluster's names to the tunnel's DNS (sudo asks
once), opens it in the WireGuard app and waits until the cluster answers.
On Linux it prints the `wg-quick` command to bring the tunnel up; when the
config's name is too long for an interface (15 characters), the command
copies it to a shorter name under `/etc/wireguard` first.

```sh
k8scmdr vpn join dev --config alice.conf   # connect with the config from step 2
k8scmdr cluster kubeconfig dev             # writes your kubeconfig, through the tunnel
k8scmdr vpn check dev                      # if anything fails: checks every step, says what to fix
```

**5. You: use it.**

```sh
k8scmdr ls                                 # the sandboxes you can see
k8scmdr project ls                         # the Projects in your catalogues
k8scmdr up --project myapp                 # your first sandbox
```

`k8scmdr vpn remove dev alice` revokes the config.

## Deploying your own app

Write a Project for it in your catalogue: the chart (from git, an OCI
registry or a local directory; or a kustomization, from git or a local
directory), the values that make it a good sandbox, the images to build from
a checkout, and any add-ons. Then:

```sh
k8scmdr render --project myapp --all-addons      # check it offline first
k8scmdr up --project myapp --source ~/src/myapp --addon ui   # build from your checkout and deploy
k8scmdr deploy alice-myapp                       # rebuild and redeploy after a change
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
    # One deploy of a PR's sandbox at a time; a cancelled one leaves its release half-applied.
    concurrency: { group: "sandbox-${{ github.event.number }}", cancel-in-progress: false }
    permissions: { id-token: write, contents: read }
    env:
      K8SCMDR_STATE_BUCKET: my-k8scmdr-state
      K8SCMDR_STATE_REGION: eu-west-2
      K8SCMDR_VERSION: 0.1.8
      NAME: pr-${{ github.event.number }}
    steps:
      - uses: actions/checkout@v4
      - uses: aws-actions/configure-aws-credentials@v4
        with: { role-to-assume: "arn:aws:iam::123456789012:role/github-ci", aws-region: eu-west-2 }
      - name: Install k8scmdr
        run: |
          curl -fsSL "https://github.com/Nodstuff/k8scmdr/releases/download/v${K8SCMDR_VERSION}/k8scmdr_${K8SCMDR_VERSION}_linux_arm64.tar.gz" |
            sudo tar xz -C /usr/local/bin k8scmdr
      - name: Join the cluster's VPN
        run: |
          sudo apt-get update && sudo apt-get install -y wireguard-tools resolvconf
          echo "$WG_CONF" > ci.conf && sudo wg-quick up ./ci.conf
          k8scmdr vpn join dev --config ci.conf --no-open --no-dns   # tells k8scmdr about the tunnel
        env: { WG_CONF: "${{ secrets.K8SCMDR_WG_CONF }}" }
      - run: k8scmdr cluster kubeconfig dev    # writes the kubeconfig, through the tunnel
      - run: >
          k8scmdr up -c dev --project myapp --source . --name "$NAME" --ttl 4h
          --catalogue https://github.com/org/k8scmdr-catalogue#main
      - run: ./test/e2e.sh "https://$NAME.dev.sbx.example.com"
      - if: always()
        run: k8scmdr down -c dev "$NAME"       # delete the sandbox, pass or fail
```

The workflow is a starting point and has not run in CI yet.
[docs/sharing.md](docs/sharing.md) covers access and VPN configs in more
detail.

## Documentation

| | |
|---|---|
| [Command reference](docs/commands.md) | Every command and flag, with examples. `k8scmdr <command> --help` prints the same. |
| [Clusters](docs/clusters.md) | Creating and destroying clusters, the platform layer, gateways, reaching a cluster without the VPN. |
| [VPN and sharing](docs/sharing.md) | The WireGuard VPN, the closed API endpoint, owners and admins, tenants outside sandboxes, inviting people and CI. |
| [Projects](docs/projects.md) | Catalogues, writing a Project, values templates, shared services and tenants. |
| [Sandboxes](docs/sandboxes.md) | What `up` does step by step, lifetimes and the reaper, the TUI. |
| [Development](docs/development.md) | The code's layout, changing the spec, running the tests. |

## The three kinds

| Kind | What it is |
|---|---|
| `Cluster` | Somewhere sandboxes run: an EKS cluster k8scmdr creates and destroys with Terraform. arm64 only. |
| `Project` | A saved, shareable recipe for one app: chart, images, add-ons, wiring to shared services. Lives in a catalogue. |
| `Sandbox` | One disposable environment: a Project or chart, a cluster, add-ons, images to build, a lifetime. Usually made from flags; a file is optional. |

`k8scmdr validate -f FILE` checks any of them against the schema. Editors
can autocomplete them from [`schemas/`](schemas/); see
[docs/development.md](docs/development.md).

## Licence

[Apache License 2.0](LICENSE).
