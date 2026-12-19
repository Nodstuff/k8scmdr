# VPN and sharing

## The VPN

With `vpn: {}` in a Cluster's spec, the platform runs a WireGuard server
behind an internet-facing load balancer on one UDP port (51820), plus a DNS
server on the tunnel that answers every `*.<cluster>.<zone>` name with the
gateway. WireGuard ignores packets not signed by a known peer, so the open
port shows nothing to a scanner; `vpn.sourceRanges` (up to 64 CIDRs)
narrows it further.

```sh
k8scmdr vpn join dev       # one command: peer, DNS, WireGuard app, connected
k8scmdr vpn check dev      # what is wrong, step by step
k8scmdr vpn ls dev         # the VPN's endpoint and every peer
k8scmdr vpn remove dev NAME   # revoke a peer; its config stops working at once
```

`join` adds this machine as a peer and writes its config to
`~/.config/k8scmdr/wireguard/k8scmdr-<cluster>.conf`. The private key stays
there; the cluster keeps public keys only. It writes
`/etc/resolver/<cluster>.<zone>` so only the cluster's names go to the
tunnel's DNS (sudo asks once), opens the config in the WireGuard app (or its
App Store page), starts the tunnel and waits until the cluster's API answers
through it. Running it again is safe: same key, same address, nothing redone.
A peer name that already has another key, such as one taken by an invite or
by a machine whose config was deleted, is refused unless `--replace`, which
gives the peer this machine's key and stops the config holding the old one.
`vpn invite` refuses an existing name the same way. A new peer's name must be
a DNS label (lowercase letters, digits and `-`, at most 63 characters); the
default `<user>-<host>` is made into one. A peer added under another name by an
earlier k8scmdr can still re-join under it.

On Linux, `join` prints the `wg-quick` command instead of opening an app.
wg-quick names the interface after the file, and interface names stop at 15
characters, so for a longer cluster name the command copies the config to
`/etc/wireguard/k8s-<cluster>.conf` (shortened, with a hash, past 11
characters) and brings that up.

`vpn check` finds this machine's peer by the key in its tunnel config, so it
works for a machine that joined with an invite under another name.

`vpn.clientCIDR` (default `10.99.0.0/24`) must be an IPv4 network of /29 or
larger. `cluster up` refuses one that overlaps the VPC's `network.cidr` or
either service network EKS may pick (`10.100.0.0/16`, `172.20.0.0/16`),
before Terraform runs.

Only the tunnel's DNS server and the cluster's service network go through
the tunnel; the rest of your traffic is untouched. The registry is a route on
the gateway too, so on the VPN you push `registry.<cluster>.<zone>/<repo>:<tag>`
and pods pull exactly that name.

### Limited peers

`k8scmdr vpn invite dev bob --limited` makes a peer for someone who only
uses what the cluster serves. The server's firewall lets it reach the
tunnel's DNS and the gateway's HTTPS port, and drops the rest: the
Kubernetes API, other Services, pods and nodes. Editing the config does not
change that.

- Limited peers get addresses from the upper half of `vpn.clientCIDR`,
  full peers from the lower half. `vpn ls` shows which is which. To change a
  peer's kind, `vpn remove` it and invite it again. A full peer an earlier
  k8scmdr put in the upper half becomes limited at the next bootstrap.
- They still reach every name on the gateway, the registry included, so set
  `spec.registry.pushAuth` too (see [The registry's login](#the-registrys-login)).
- A cluster made by an earlier k8scmdr needs `k8scmdr cluster bootstrap`
  first, which restarts the VPN; the invite says so.
- Once a cluster has a limited peer, an earlier k8scmdr refuses to bootstrap
  it or change its peers (`peers.json: cannot unmarshal object`), because it
  would drop the limits. Upgrade it.

### The registry's login

By default anyone in the cluster or on its VPN can push to the registry, and
so replace an image a pod runs. To ask for a login to push or delete:

```yaml
spec:
  registry:
    pushAuth:
      clients:
        - namespace: hub           # gets a copy of the login
          secretName: push-login   # default k8scmdr-registry-push
```

Pulling stays anonymous. k8scmdr generates the login once, in the Secret
`k8scmdr-registry-push` in `k8scmdr-system`, and copies its `username` and
`password` to each client namespace. An app that reads them at start needs a
restart after that. k8scmdr's own
pushes use it. ko and docker need it once per machine:

```sh
kubectl -n k8scmdr-system get secret k8scmdr-registry-push -o jsonpath='{.data.password}' |
  base64 -d | ko login registry.dev.<zone> -u k8scmdr --password-stdin
```

Turning it on restarts the registry, so pulls fail for a few seconds.

### The closed API endpoint

Once `join` has a working tunnel, it closes the API's public endpoint
(`--keep-public-api` leaves it open). From then on every machine reaches
the API through the tunnel. If the tunnel is down, k8scmdr says so instead
of timing out. Newcomers need a VPN config from someone already connected;
see below.

## Owners and admins

Several people, and CI, can use one cluster. Each sandbox belongs to whoever
first deployed it. Only its owner or a cluster admin may deploy, extend or
delete it. Everyone else sees only their own sandboxes in `ls` and the TUI;
admins see all of them. Shared things (the core, the registry, the gateway)
stay visible to everyone.

```yaml
spec:
  owner: alice            # always an admin
  admins: [bob]           # may change every sandbox
  access:
    roles:                # IAM roles besides the creator's, such as CI's
      - arn:aws:iam::123456789012:role/github-ci
```

The IAM role that ran the cluster's first `cluster up` keeps cluster-admin
in EKS whoever runs `cluster up` later; k8scmdr records it in the cluster's
`k8scmdr.dev/admin-role` annotation. Anyone else, another person's SSO role
or CI's, reaches the API only when listed in `spec.access.roles`. A cluster
made before k8scmdr recorded the role keeps the one its admin entry already
has: the next `cluster up` reads it from Terraform state. To hand the
cluster to another role, set the annotation in the file:

```yaml
metadata:
  annotations:
    k8scmdr.dev/admin-role: arn:aws:iam::123456789012:role/platform-admin
```

If the old or the new role is also in `spec.access.roles`, that `cluster up`
deletes one access entry for the role and creates another in the same
apply, in no set order, so EKS can refuse the create once with
`ResourceInUseException`; run `cluster up` again.

A person is known by their AWS session name without any `@domain`. For AWS
SSO that is the part of your email before the `@`.

The cluster enforces this itself, with a ValidatingAdmissionPolicy on every
namespace labelled `k8scmdr.dev/owner`, so `kubectl` and `helm` by hand get
the same answer as k8scmdr. Service accounts, such as the reaper's, are not
limited.

This keeps people out of each other's sandboxes; it is not a security
boundary. Everyone with access is cluster-admin in Kubernetes terms and can,
for example, read the shared services' credentials. For an app that deploys
outside sandboxes, see [Tenants outside sandboxes](#tenants-outside-sandboxes).

## Tenants outside sandboxes

An app that deploys itself with `kubectl` or Helm, rather than as a
sandbox, can run with a kubeconfig limited to its own namespaces. Name it in
the cluster's spec:

```yaml
spec:
  access:
    namespaced:
      - name: hub                 # the user is k8scmdr:access:hub
        namespaces: [hub, hub-jobs]
```

`k8scmdr cluster up` creates any of those namespaces that are missing and
binds the identity in each. Then:

```sh
export KUBECONFIG=$(k8scmdr cluster kubeconfig dev --as hub)
```

In each of its namespaces the identity has Kubernetes's `admin` role, plus
the platform's namespaced kinds: routes onto the shared Gateway, Portus's
AI gateway kinds and CloudNativePG clusters. Everything else is refused,
including:

- the platform's Helm releases and namespaces, such as `cnpg-system` and
  `portus-system`;
- other tenants' and sandboxes' namespaces;
- cluster-scoped objects, such as ClusterRoles, ClusterRoleBindings and
  CRDs. Apply those with the admin kubeconfig, deliberately.

The kubeconfig holds the same AWS credentials as yours: it impersonates
the identity, and anyone holding it could drop that. It prevents mistakes,
such as a `helm upgrade` against a platform release, not intent.

- Its namespaces may reach the core's Postgres and NATS, so an app there
  can use a tenant from `k8scmdr tenant create`. An app deployed some other
  way reaches them once its namespace is in the cluster's
  `spec.coreClients`, which opens the network only, with no Kubernetes
  permissions. List it there before the next `cluster up`. Pods in other
  namespaces cannot; see [The platform](clusters.md#the-platform).
- Removing an identity, or one of its namespaces, removes its RoleBindings
  at the next `cluster up`. The namespaces stay, with what is in them.
- The file is written for the way this machine reaches the cluster now
  (the VPN or the public endpoint). Run the command again after joining or
  leaving the VPN.

## Inviting people and CI

Whoever uses the IAM role that created the cluster already has API access;
other roles go in `spec.access.roles`. Because the public endpoint is
closed, a newcomer also needs a VPN config, which an admin makes:

```sh
k8scmdr vpn invite dev alice                  # writes alice.conf, for a person
k8scmdr vpn invite dev ci --dns -o ci.conf    # for a CI runner: all its DNS through the tunnel
```

The config holds a private key, so hand it over as a secret.
`k8scmdr vpn remove dev alice` revokes it.

- **A person** runs `k8scmdr vpn join dev --config alice.conf`. It
  installs the config where k8scmdr looks for the tunnel, sends the
  cluster's names to the tunnel's DNS, opens it in the WireGuard app and
  waits until the cluster answers. Then `k8scmdr cluster kubeconfig dev`
  writes their kubeconfig from the state bucket. Their AWS identity must
  already be allowed in; see the
  [README](../README.md#joining-a-cluster-someone-else-runs).
- **A CI job** stores the config as a secret, runs
  `sudo wg-quick up ./ci.conf`, then
  `k8scmdr vpn join dev --config ci.conf --no-open --no-dns` so k8scmdr
  finds the tunnel. `--dns` sends all of the runner's lookups through the
  tunnel, which answers the cluster's names and forwards the rest. See the
  workflow in the [README](../README.md#in-ci).

Importing the config in the WireGuard app by hand also brings the tunnel
up, but k8scmdr does not know about it: it keeps trying the closed public
endpoint. Use `vpn join --config`.
