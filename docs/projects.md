# Projects

A **Project** is a saved recipe for one app: its chart, the values that make
it a good sandbox, the images to build, how it uses the shared services, and
its optional add-ons. Projects live in **catalogues**, not in k8scmdr. A
catalogue is any directory or git repo laid out as
`projects/<name>/project.yaml`. List yours in `~/.config/k8scmdr/config.yaml`,
or pass `--catalogue` (repeatable):

```yaml
catalogues:
  - ~/src/k8scmdr-catalogue                        # a local directory
  - https://github.com/org/k8scmdr-catalogue#main  # or a git repo at a ref
```

```sh
k8scmdr project ls    # every Project in your catalogues, its add-ons and shared services
```

## Writing a Project

[`examples/project.yaml`](../examples/project.yaml) is a complete one. The
parts:

```yaml
apiVersion: k8scmdr.dev/v1alpha1
kind: Project
metadata:
  name: myapp
spec:
  chart:
    source:
      git: { url: https://github.com/org/myapp, ref: main }   # or oci:, or a local path:
    path: deploy/chart
    valuesFiles: [values-dev.yaml]       # from the chart's source
  valuesFiles: [sandbox.yaml]            # from this Project's catalogue directory
  images:                                # built from --source, pushed to the cluster
    - name: myapp
      repositoryKey: image.repository    # where the chart takes the image
      tagKey: image.tag
  always:
    values: { replicas: 1 }
  addons:
    ui:
      description: The web UI
      enable: [ui]                       # sets ui.enabled=true
  gateway: envoy                         # optional; otherwise the cluster's, else Portus
  clusterScoped:                         # optional; see "Cluster-scoped objects"
    - { kind: ClusterRole, name: "myapp-*" }
```

`k8scmdr validate -f project.yaml` checks it against the schema, and
editors autocomplete it from `schemas/project.schema.json`.

## Checking a Project

`render` builds the release exactly as `up` will (with placeholder tenants),
renders it offline like `helm template`, and fails if anything cannot run in
a sandbox namespace: cluster-scoped kinds the Project does not allow (see
below), `crds/`, objects aimed at other
namespaces, `<x>.enabled` toggles the chart does not have, `drop` rules that
match nothing and, with `-c`, kinds the cluster does not serve.

```sh
k8scmdr render --project myapp --all-addons                  # summary and check
k8scmdr render --project myapp --core nats=own -o manifest   # the YAML
k8scmdr render --project myapp --source ~/src/myapp          # your checkout, not the Project's ref
k8scmdr render -f sandbox.yaml -c dev                        # a Sandbox file, checked against a cluster
```

## Cluster-scoped objects

By default a chart may not create cluster-scoped objects (ClusterRoles,
webhooks, a ValidatingAdmissionPolicy and so on): two sandboxes would fight
over them, and `render` and `up` refuse. A Project that needs some lists them
in `spec.clusterScoped`. This is part of the reviewed recipe, so the
catalogue decides what a sandbox may create cluster-wide.

```yaml
spec:
  clusterScoped:
    - kind: ClusterRole
      name: "myapp-*"            # * and ? match; leave name out for every object of the kind
    - kind: ClusterRoleBinding
      name: "myapp-*"
    - kind: ValidatingAdmissionPolicy
      name: "myapp-*"
    - kind: ValidatingAdmissionPolicyBinding
      name: "myapp-*"
```

Only cluster-scoped objects need an entry. An object that matches no entry is
still refused, and the message names `spec.clusterScoped`. `crds/` files and
objects aimed at other namespaces are still refused.

What k8scmdr does with the ones you allow:

- Helm creates them with the rest of the release, so `helm uninstall`
  removes them. `down` and the reaper uninstall the release first. If that
  fails, they stop and keep the namespace, so nothing leaks; the reaper tries
  again on its next sweep.
- They are labelled `k8scmdr.dev/sandbox=<name>` and `k8scmdr.dev/owner=<owner>`,
  the same labels the sandbox's namespace has. `status NAME` lists them.
- The sandbox's record keeps the list, for `down` and `status`.

### Name them for each sandbox

A cluster-scoped name is shared by the whole cluster. Every sandbox of a
Project installs the same release name (the Project's), so the release name
does not tell sandboxes apart. The release's namespace, `sbx-<name>`, does.
Put it in each cluster-scoped name:

```yaml
metadata:
  name: myapp-{{ .Release.Namespace }}-signer
```

If two sandboxes use the same name, Helm refuses to take the object over, and
k8scmdr says so before anything is installed:

```
installing myapp: ClusterRole "myapp-signer" already belongs to sandbox alice-myapp (namespace sbx-alice-myapp), so sandbox bob-myapp cannot install it.
A cluster-scoped object is shared by the whole cluster: the chart must name it for each sandbox, for example with {{ .Release.Namespace }} (the release name is the Project's, the same in every sandbox). Nothing was installed
```

A Project with a fixed name can have one sandbox at a time.

The ownership policy does not cover cluster-scoped objects, labelled or not:
Kubernetes does not tie them to a namespace. Helm's ownership check is what
keeps one sandbox's from another's.

## Values

Values are layered in this order, later winning: the chart's
`chart.valuesFiles`, the Project's `valuesFiles`, `always`, each shared
service's wiring for its mode, each add-on (with its `requires`), then the
built images. Strings in a Project are Go templates:

| Template | Gives |
|---|---|
| `{{ .Host "app" }}` | `<sandbox>-app.<cluster>.<zone>`; `{{ .Host "" }}` is `<sandbox>.<cluster>.<zone>` |
| `{{ .Tenant.<service>.<key> }}` | a tenant's connection detail, such as `.Tenant.nats.url`; `secret` names the Secret holding them all |
| `{{ .Gateway.Name }}`, `.Namespace`, `.Section` | the shared Gateway listener to attach HTTPRoutes to |
| `{{ random "name" }}` | a random value that stays the same for the sandbox's life |
| `{{ .Registry }}`, `{{ .Sandbox.Name }}`, `{{ .Cluster.Domain }}` | what they say |

Two escape hatches, for charts that cannot be configured into shape:
`secrets` (Secrets with fixed names the chart expects, created before
install) and `drop` (rendered objects to remove). Prefer values.

## kustomize Projects

An app that deploys with kustomize needs no chart. Set `spec.kustomize`
instead of `spec.chart`; exactly one of the two is allowed.

```yaml
apiVersion: k8scmdr.dev/v1alpha1
kind: Project
metadata:
  name: myapp
spec:
  kustomize:
    source:
      git: { url: https://example.com/org/myapp, ref: main }   # or a local path; not oci
    path: deploy/overlays/sandbox        # the directory with kustomization.yaml
  images:
    - name: myapp
      match: example.com/org/myapp       # the image: to replace, without its tag
  always:
    secrets:
      db: { password: '{{ random "db" }}' }
    drop:
      - { kind: Service, name: debug }
```

How it works:

- k8scmdr still installs a Helm release, so `up`, `down`, `status`, the
  reaper and `render` work as for a chart. The release has no templates. A
  Helm post-renderer builds the kustomization and returns that as the
  manifests, and `drop` rules run on it afterwards.
- `render` builds the same way and runs the same checks: cluster-scoped
  kinds and objects in other namespaces fail. Do not set `namespace:` in the
  kustomization; the sandbox's namespace is used for everything without one.
- A git source is checked out whole, because a kustomization may use bases and
  components from outside its own directory (`../../base`).
- Built images replace the `image:` of every container and init container in
  Deployments, StatefulSets, DaemonSets, Jobs, CronJobs and Pods whose
  repository (the image without its tag or digest) equals `match`. Without
  `match`, a repository equal to the image's `name`, or ending in `/name`,
  matches. It is the same as a kustomize `images:` override.
- There are no Helm values. `valuesFiles`, and `values` and `enable` in
  `always`, a shared service's wiring or an add-on, are rejected with a
  message naming the field. `secrets` and `drop` work. To give the app a
  tenant's details, put them in a Secret with `secrets` and read that
  Secret from the kustomization.

## Shared services and tenants

`spec.core` on a Cluster lists shared services it runs once, in
`k8scmdr-core`. Each sandbox whose Project uses them gets a tenant rather
than its own copy:

```yaml
spec:
  core:
    postgres: { storage: 20Gi }   # pgvector image; tenant = database + role
    nats: { storage: 10Gi }       # JetStream; tenant = account with a quota
    auth: { provider: dex }       # tenant = OIDC client; needs gateway.implementation
```

A Project maps each service it uses to its wiring: the values that point
the chart at its tenant, per mode. A sandbox picks each service's mode with
`--core` (`tenant` by default, or `own` to deploy the chart's own copy):

```sh
k8scmdr up --project myapp --core nats=own   # its own NATS; a tenant on the others
```

Each service's options come from the Project: postgres `extensions`; nats
`maxMem`, `maxFile`; dex `public`, `redirectURIs`. Unknown options are
errors. Tenants can be managed by hand too:

```sh
k8scmdr tenant create t1 -c dev --pg-extension vector   # prints in-cluster URLs and credentials
k8scmdr tenant get t1 -c dev                            # prints them again
k8scmdr tenant ls -c dev                                # every tenant, sandboxes' included
k8scmdr tenant delete t1 -c dev                         # drops the database, streams, account and client
```

A tenant's details live in the Secret `tenant-<name>` in `k8scmdr-core`;
creating it again keeps its passwords. Dex's admin login is in
`core-dex-admin`. Tenants cannot connect to each other's databases.
Postgres and NATS admit only sandboxes' namespaces, the namespaces in
`spec.access.namespaced` or `spec.coreClients` and the VPN, so an app that
uses a tenant made here must run in one of those. For an app outside
sandboxes, list its namespace in the cluster's `spec.coreClients` and run
`cluster up` (see [clusters.md](clusters.md#the-platform)):

```yaml
spec:
  coreClients: [billing]
```

To stop running a service, remove it from `spec.core` and run `cluster up`.
It refuses, before Terraform changes anything, while any tenant still has
details on that service, and names them; delete those tenants first. The
platform install then uninstalls the service. A volume it had stays in
`k8scmdr-core` until the cluster goes.
