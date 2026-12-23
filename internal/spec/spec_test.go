package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

func TestExamplesAreValid(t *testing.T) {
	files, err := filepath.Glob("../../examples/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no examples found: %v", err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			r, err := os.Open(f)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			docs, err := Parse(r)
			if err != nil {
				t.Fatalf("example should be valid:\n%v", err)
			}
			if len(docs) != 1 {
				t.Fatalf("want 1 document, got %d", len(docs))
			}
		})
	}
}

func TestDefaultsAreApplied(t *testing.T) {
	docs, err := Parse(strings.NewReader(`
apiVersion: k8scmdr.dev/v1alpha1
kind: Sandbox
metadata: {name: s1}
spec:
  project: podinfo
  target: {cluster: dev}
  core:
    postgres: {}
`))
	if err != nil {
		t.Fatal(err)
	}
	sbx := docs[0].Object.(*v1alpha1.Sandbox)
	if sbx.Spec.TTL == nil || sbx.Spec.TTL.Duration != 24*time.Hour {
		t.Errorf("ttl: want default 24h, got %v", sbx.Spec.TTL)
	}
	if got := sbx.Spec.Core["postgres"].Mode; got != v1alpha1.CoreModeTenant {
		t.Errorf("core.postgres.mode: want default tenant, got %q", got)
	}
}

func TestMultiDocument(t *testing.T) {
	docs, err := Parse(strings.NewReader(`# leading comment only
---
apiVersion: k8scmdr.dev/v1alpha1
kind: Sandbox
metadata: {name: a}
spec: {project: p, target: {cluster: c}}
---
apiVersion: k8scmdr.dev/v1alpha1
kind: Sandbox
metadata: {name: Bad_Name}
spec: {project: p, target: {cluster: c}}
`))
	if len(docs) != 1 || docs[0].Name != "a" {
		t.Fatalf("want the one valid document returned, got %+v", docs)
	}
	if err == nil || !strings.Contains(err.Error(), "DNS label") {
		t.Fatalf("want the bad name reported, got %v", err)
	}
}

func TestInvalid(t *testing.T) {
	const sandboxHead = "apiVersion: k8scmdr.dev/v1alpha1\nkind: Sandbox\nmetadata: {name: s1}\n"
	const projectHead = "apiVersion: k8scmdr.dev/v1alpha1\nkind: Project\nmetadata: {name: app}\n"
	const clusterHead = "apiVersion: k8scmdr.dev/v1alpha1\nkind: Cluster\nmetadata: {name: c1}\n"
	cases := []struct {
		name, doc, want string
	}{
		{"wrong apiVersion", "apiVersion: v1\nkind: Sandbox\nmetadata: {name: a}\nspec: {}\n", `apiVersion: must be "k8scmdr.dev/v1alpha1"`},
		{"unknown kind", "apiVersion: k8scmdr.dev/v1alpha1\nkind: Thing\nmetadata: {name: a}\n", "kind: must be one of"},
		{"missing name", "apiVersion: k8scmdr.dev/v1alpha1\nkind: Sandbox\nspec: {project: p, target: {cluster: c}}\n", "metadata.name: Required value"},
		{"name too long", "apiVersion: k8scmdr.dev/v1alpha1\nkind: Sandbox\nmetadata: {name: this-name-is-far-too-long}\nspec: {project: p, target: {cluster: c}}\n", "at most 20 characters"},
		{"unknown field", sandboxHead + "spec: {project: p, target: {cluster: c}, ttll: 1h}\n", "spec.ttll: unknown field"},
		{"project and chart", sandboxHead + "spec: {project: p, chart: {source: {path: .}}, target: {cluster: c}}\n", "set exactly one of project and chart"},
		{"neither project nor chart", sandboxHead + "spec: {target: {cluster: c}}\n", "set exactly one of project and chart"},
		{"two chart sources", sandboxHead + "spec: {chart: {source: {path: ., oci: {ref: 'oci://x/y'}}}, target: {cluster: c}}\n", "set exactly one of path, git and oci"},
		{"project with chart and kustomize", projectHead + "spec: {chart: {source: {path: .}}, kustomize: {source: {path: .}}}\n", "set exactly one of chart and kustomize"},
		{"project with neither", projectHead + "spec: {}\n", "set exactly one of chart and kustomize"},
		{"kustomize from oci", projectHead + "spec: {kustomize: {source: {oci: {ref: 'oci://x/y'}}}}\n", "can't come from oci"},
		{"kustomize with valuesFiles", projectHead + "spec: {kustomize: {source: {path: .}}, valuesFiles: [v.yaml]}\n", "valuesFiles can't be used with kustomize"},
		{"kustomize with always values", projectHead + "spec: {kustomize: {source: {path: .}}, always: {values: {a: 1}}}\n", "spec.always.values: kustomize Projects have no Helm values"},
		{"kustomize with core enable", projectHead + "spec: {kustomize: {source: {path: .}}, core: {db: {tenant: {enable: [x]}}}}\n", "spec.core.db.tenant.enable: kustomize Projects have no Helm values"},
		{"kustomize with addon values", projectHead + "spec: {kustomize: {source: {path: .}}, addons: {ui: {values: {a: 1}}}}\n", "spec.addons.ui.values: kustomize Projects have no Helm values"},
		{"sandbox without a cluster", sandboxHead + "spec: {project: p, target: {}}\n", "spec.target.cluster: Required value"},
		{"bad core mode", sandboxHead + "spec: {project: p, target: {cluster: c}, core: {postgres: {mode: shared}}}\n", `Unsupported value: "shared"`},
		{"k3s provider", clusterHead + "spec: {provider: k3s, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}}\n", `Unsupported value: "k3s"`},
		{"cluster without eks", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, dns: {zone: sbx.example.com}}\n", "spec.eks: Required value"},
		{"cluster without aws", clusterHead + "spec: {provider: eks, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}}\n", "spec.aws: Required value"},
		{"public without portus", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, gateway: {public: {hostnames: [{name: shop, namespaces: [shop]}]}}}\n", "need implementation: portus"},
		{"ai gateway on envoy", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, gateway: {implementation: envoy, portus: {aiGateway: {}}}}\n", "need implementation: portus"},
		{"network not created", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', network: {cidr: 10.0.0.0/16}, nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}}\n", "create must be true"},
		{"x86 node group", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.35', nodeGroups: [{name: g, instanceTypes: [c6a.2xlarge]}]}, dns: {zone: sbx.example.com}}\n", "instanceTypes[0]"},
		{"reserved tag", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2, tags: {k8scmdr.dev/cluster: x}}, eks: {version: '1.35', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}}\n", "set by k8scmdr"},
		{"bad account", clusterHead + "spec: {provider: eks, aws: {accountId: '42', region: us-west-2}, eks: {version: '1.35', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}}\n", "accountId"},
		{"min above max", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.35', nodeGroups: [{name: g, instanceTypes: [m8g.large], min: 5, max: 2}]}, dns: {zone: sbx.example.com}}\n", "min must not exceed max"},
		{"two zones, one node", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large], zones: 2}]}, dns: {zone: sbx.example.com}}\n", "zones: 2 needs min of at least 2"},
		{"namespaced access to a platform namespace", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, access: {namespaced: [{name: hub, namespaces: [hub, cnpg-system]}]}}\n", "the platform's own namespaces"},
		{"namespaced access to kube-system", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, access: {namespaced: [{name: hub, namespaces: [kube-system]}]}}\n", "the platform's own namespaces"},
		{"namespaced access without namespaces", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, access: {namespaced: [{name: hub, namespaces: []}]}}\n", "namespaces"},
		{"two identities with one name", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, access: {namespaced: [{name: hub, namespaces: [a]}, {name: hub, namespaces: [b]}]}}\n", "each namespaced identity needs its own name"},
		{"pod identity with no bucket", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}], podIdentities: [{name: data, namespace: app, serviceAccount: data, s3: {}}]}, dns: {zone: sbx.example.com}}\n", "name at least one bucket"},
		{"pod identity on the state bucket", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}], podIdentities: [{name: data, namespace: app, serviceAccount: data, s3: {readWrite: [k8scmdr-state-123456789012-us-west-2]}}]}, dns: {zone: sbx.example.com}}\n", "state buckets"},
		{"pod identity in a platform namespace", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}], podIdentities: [{name: data, namespace: external-secrets, serviceAccount: external-secrets, s3: {read: [bucket-a]}}]}, dns: {zone: sbx.example.com}}\n", "the platform's own namespaces"},
		{"two pod identities for one service account", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}], podIdentities: [{name: a, namespace: app, serviceAccount: data, s3: {read: [bucket-a]}}, {name: b, namespace: app, serviceAccount: data, s3: {read: [bucket-b]}}]}, dns: {zone: sbx.example.com}}\n", "only one pod identity"},
		{"pod identity name too long for IAM", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}], podIdentities: [{name: abcdefghijabcdefghijabcdefghijabc, namespace: app, serviceAccount: data, s3: {read: [bucket-a]}}]}, dns: {zone: sbx.example.com}}\n", "podIdentities[0].name"},
		{"disk below the AMI's 20 GiB", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large], diskSize: 10}]}, dns: {zone: sbx.example.com}}\n", "diskSize"},
		{"vpc cidr not a CIDR", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}], network: {create: true, cidr: 10.60.0.0}}, dns: {zone: sbx.example.com}}\n", "network.cidr"},
		{"vpn client cidr not a CIDR", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, vpn: {clientCIDR: 10.99.0.0/33}}\n", "vpn.clientCIDR"},
		{"vpn client cidr too small", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, vpn: {clientCIDR: 10.99.0.0/30}}\n", "vpn.clientCIDR"},
		{"vpn client cidr IPv6", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, vpn: {clientCIDR: 'fd00::/64'}}\n", "vpn.clientCIDR"},
		{"vpn source range not a CIDR", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, vpn: {sourceRanges: [office]}}\n", "vpn.sourceRanges"},
		{"public tls mode unknown", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, gateway: {implementation: portus, public: {hostnames: [{name: shop, namespaces: [shop], tls: Reencrypt}]}}}\n", `Unsupported value: "Reencrypt"`},
		{"two public hostnames with one name", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, gateway: {implementation: portus, public: {hostnames: [{name: shop, namespaces: [shop]}, {name: shop, namespaces: [shop], tls: Passthrough}]}}}\n", "each public hostname needs its own name"},
		{"public source range not a CIDR", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, gateway: {public: {hostnames: [{name: shop, namespaces: [shop]}], sourceRanges: ['203.0.113.0/24', '1.2.3.4']}}}\n", "gateway.public.sourceRanges"},
		{"too many vpn source ranges", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, vpn: {sourceRanges: [" + hostRanges(65) + "]}}\n", "vpn.sourceRanges: Too many"},
		{"external-secrets namespace not a DNS label", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, operators: {externalSecrets: {namespaces: [Team_A]}}}\n", "operators.externalSecrets.namespaces[0]"},
		{"core client in kube-system", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, coreClients: [billing, kube-system]}\n", "cannot be core clients"},
		{"core client not a DNS label", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}, coreClients: [Billing]}\n", "coreClients[0]"},
		{"three zones", clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large], min: 3, zones: 3}]}, dns: {zone: sbx.example.com}}\n", "zones"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			docs, err := Parse(strings.NewReader(tc.doc))
			if err == nil {
				t.Fatalf("want an error containing %q, got valid docs %+v", tc.want, docs)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error containing %q, got:\n%v", tc.want, err)
			}
		})
	}
}

func TestTwoZonesWithTwoNodes(t *testing.T) {
	const clusterHead = "apiVersion: k8scmdr.dev/v1alpha1\nkind: Cluster\nmetadata: {name: c1}\n"
	docs, err := Parse(strings.NewReader(clusterHead + "spec: {provider: eks, aws: {accountId: '123456789012', region: us-west-2}, eks: {version: '1.37', nodeGroups: [{name: g, instanceTypes: [m8g.large], min: 2, max: 4, zones: 2}, {name: h, instanceTypes: [m8g.large]}]}, dns: {zone: sbx.example.com}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ngs := docs[0].Object.(*v1alpha1.Cluster).Spec.EKS.NodeGroups
	if ngs[0].Zones != 2 || ngs[1].Zones != 1 {
		t.Fatalf("zones = %d, %d; want 2 and the default 1", ngs[0].Zones, ngs[1].Zones)
	}
}

func TestKustomizeProjectIsValid(t *testing.T) {
	docs, err := Parse(strings.NewReader(`
apiVersion: k8scmdr.dev/v1alpha1
kind: Project
metadata: {name: app}
spec:
  kustomize:
    source: {git: {url: 'https://example.com/org/app.git'}}
    path: overlays/sandbox
  images: [{name: app, match: example.com/org/app}]
  always:
    secrets: {db: {password: '{{ random "pw" }}'}}
    drop: [{kind: Service, name: debug}]
`))
	if err != nil {
		t.Fatal(err)
	}
	p := docs[0].Object.(*v1alpha1.Project)
	if p.Spec.Chart != nil || p.Spec.Kustomize == nil || p.Spec.Kustomize.Path != "overlays/sandbox" {
		t.Errorf("spec = %+v", p.Spec)
	}
}

// hostRanges is n distinct /32 CIDRs, comma-separated.
func hostRanges(n int) string {
	r := make([]string, n)
	for i := range r {
		r[i] = fmt.Sprintf("203.0.113.%d/32", i)
	}
	return strings.Join(r, ", ")
}
