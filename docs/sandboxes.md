# Sandboxes

```sh
k8scmdr up --project myapp --source ~/src/myapp --addon ui   # or: k8scmdr up -f sandbox.yaml
k8scmdr deploy NAME            # rebuild and redeploy as last brought up (--only IMG, --no-build)
k8scmdr ls                     # sandboxes on every cluster: readiness, expiry, the first problem
k8scmdr status NAME            # workloads, pods, URLs, recent warnings, what it owns elsewhere
k8scmdr logs NAME [POD] -f     # every pod and container, or those starting with POD
k8scmdr extend NAME --for 72h  # keep it longer than its lifetime
k8scmdr down NAME              # routes, release, images, owned namespaces, tenant, namespace and volumes
k8scmdr                        # the TUI
```

`-c CLUSTER` is needed only when this machine knows more than one cluster.
`--name` sets the sandbox's name (default `<user>-<project>`, with `<user>`
your name on the cluster, cut short when the name would pass 20
characters). Older versions used your OS user name, cut at 20 characters:
if you already have a sandbox of the same Project under that name and none
under the new one, `up` without `--name` updates it and says so. `up`
refuses a name already used by a sandbox of another Project. Without `--source`, nothing is built and the chart's own images run.

## What `up` does

1. Installs the cluster's gateway, if it has none yet (see
   [clusters.md](clusters.md#gateway)).
2. Creates the namespace `sbx-<name>`, labelled with its sandbox, owner and
   Project, and the NetworkPolicy `k8scmdr-sandbox`, which admits only the
   sandbox's own namespaces, the gateway, the VPN and the CloudNativePG
   operator (see
   [clusters.md](clusters.md#the-platform)).
3. Creates one tenant on the shared services that are in `tenant` mode.
   Each service's details go into the Secret `k8scmdr-<svc>` in the
   namespace.
4. Builds images from the `--source` checkout for linux/arm64 and pushes
   them to `registry.<cluster>.<zone>/<name>/<image>`, tagged with the
   commit (plus a timestamp when the tree is dirty). ko for `ko:` images;
   for Dockerfiles, Docker if its daemon answers, else Apple's `container`.
   Every image's `prepare` command runs first, one at a time, in the
   checkout; then up to three images build at once.
5. Renders and checks the chart as `render` does, against the cluster's API,
   before anything is applied.
6. Creates the Project's `secrets`, then runs `helm upgrade --install`,
   waiting for its hooks, with `drop` applied as a post-renderer. Then it
   waits for the Deployments and StatefulSets itself, 20 minutes in all. It
   does not use `--wait`, which runs post-install hooks only once the
   workloads are ready: a chart whose pods wait on a post-install migration
   would never come up. Namespaces the release made get `k8scmdr-sandbox`
   too. A release left half-applied by a deploy that was
   killed is undone by the next deploy, once those 20 minutes have passed;
   until then `up` says another operation is in progress. Once the sandbox
   is ready, the images earlier deploys pushed that this one no longer runs
   are deleted from the registry.

What a deploy generates (`{{ random }}` values, image tags, the spec) is kept
in the Secret `k8scmdr-sandbox` in the namespace, so running `up` or
`deploy` again keeps passwords that volumes already hold.

Only the sandbox's owner or a cluster admin can deploy, extend or delete it;
see [sharing.md](sharing.md#owners-and-admins).

## Namespaces a sandbox owns

Some apps create namespaces at run time, such as one per tenant or per
agent. Any namespace labelled `k8scmdr.dev/sandbox=<name>` belongs to
sandbox `<name>`. `status NAME` lists them, and `down` and the reaper delete
them with the sandbox. They go after the release is uninstalled (so the app
that makes them has stopped) and before the sandbox's own namespace.

### Labelling them

The app must label each namespace it creates. The sandbox's namespace
carries both labels, so the app reads them from there and copies them:

1. Read the labels from its own namespace, through the API
   (`GET /api/v1/namespaces/$POD_NAMESPACE`) or from environment variables
   the chart sets.
2. Create each new namespace with `k8scmdr.dev/sandbox` and
   `k8scmdr.dev/owner` copied across.

```yaml
metadata:
  name: app-tenant1
  labels:
    k8scmdr.dev/sandbox: alice-myapp     # copied from sbx-alice-myapp
    k8scmdr.dev/owner: alice             # copied from sbx-alice-myapp
```

The app's service account needs `get` on its own namespace and `create` on
namespaces. It is a `system:` user, so the ownership policy lets it create
namespaces carrying `k8scmdr.dev/owner`. Once they exist they are protected
like the sandbox's own: only the owner or an admin can change them or what is
in them. A person cannot create one in someone else's name.

### What `down` will not delete

`down` deletes a labelled namespace only if all of these are true. Otherwise
it leaves the namespace and says why, and `status` shows the same list.

- Its `k8scmdr.dev/owner` label is missing or equals the sandbox's owner.
- It is not `default`, `kube-*`, `k8scmdr-system`, `k8scmdr-core`, a platform
  add-on's or operator's namespace (`cert-manager`, `envoy-gateway-system`,
  `portus-system`, `cnpg-system`, `external-secrets`), or any `sbx-*`
  namespace.
- It was not created before the sandbox. Labelling an old namespace does
  not hand it to a sandbox.
- The sandbox still exists. A namespace labelled for a sandbox that is gone
  is never deleted, and the reaper logs it, once. `down` of a sandbox that
  does not exist fails and deletes nothing, not even a core tenant of that
  name: nothing proves the tenant was the sandbox's. `k8scmdr tenant delete`
  removes one.

Each delete also checks the namespace's UID, so one replaced since it was
listed is left alone. A label is not proof of who made a namespace: someone
who can edit namespaces can label one that has no owner label, if it is newer
than the sandbox. Apps should always copy the owner label.

## Lifetimes and the reaper

Every sandbox expires. `up` and `deploy` stamp the namespace with
`k8scmdr.dev/expires-at`: the sandbox's `ttl` (or `up --ttl`, default 24h)
from that deploy, so a sandbox in use stays. The expiry is stamped again
once a deploy is ready, so a slow build does not eat into it. `ls` shows it,
and `k8scmdr extend NAME --for 72h` moves it, as does `e` in the TUI.

The reaper is one pod in `k8scmdr-system`. Every 30 seconds it deletes each
sandbox whose time has passed, the same way `down` does: its HTTPRoutes, its
release (with hooks, which also removes the cluster-scoped objects it made),
its images in the registry, the namespaces it owns, its tenant, then its
namespace and volumes. It reads each sandbox's expiry again just before
deleting it, so one extended or redeployed during a sweep stays. A namespace
that only carries a sandbox's label never expires the sandbox; only
`sbx-<name>` does.

`ls` and `status` show an expiry that has passed as `overdue`. A sandbox more
than 30 minutes overdue means the reaper is down or failing to delete it, so
both print a warning that points at the reaper's logs.

The reaper is a small linux/arm64 binary (`cmd/k8scmdr-reaper`) carried
inside k8scmdr. `cluster up` pushes it as a one-layer image to the cluster's
own registry, so it needs no public registry and always matches the k8scmdr
that installed it. The pod names the image by digest, so pushing over its
tag changes nothing. It restarts only when the reaper or the Cluster's spec
changes. Its ClusterRole may get, list, watch and delete anything in the
cluster, because uninstalling a sandbox's chart with Helm may have to delete,
and watch until gone, any kind the chart made. That is accepted because the
pod names its image by digest, so only the reaper binary k8scmdr pushed runs
with the role; anyone who can change the reaper's Deployment in
`k8scmdr-system` can use it too, so keep that namespace to cluster admins.
It writes only the gateway's client-CA ConfigMap in
`k8scmdr-system` and, in `k8scmdr-core`, the NATS account list and the NATS
pods it nudges to reload it.

## The TUI

`k8scmdr` with no arguments opens the TUI, which does everything above
without remembering a command:

| Key | |
|---|---|
| `n` | New sandbox: pick a Project from your catalogues, then its name, checkout, add-ons, shared-service modes, cluster, gateway and lifetime. Progress shows as a checklist, then its URL and login. |
| `enter` | Open the sandbox: URLs, login, expiry, workloads, pods, warnings. `tab` switches to its logs. |
| `l` | Its logs, every pod in its own colour. `p` cycles through pods, `f` follows. |
| `d` | Rebuild and redeploy it. |
| `e` | Keep it longer: 2 hours to a week. |
| `x` | Delete it, after you confirm. |
| `o` / `c` | Open its URL; copy its password. |
| `t` | A deploy keeps running if you leave its screen; `t` brings it back. |

The list covers every cluster this machine has a kubeconfig for, with each
sandbox's state, pods, age and expiry. The form suggests the checkout you
last built a Project from. Everything runs through the same code as the CLI.
