package sandbox

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"

	"github.com/Nodstuff/k8scmdr/internal/project"
)

func route(ns, name string, hosts ...string) *unstructured.Unstructured {
	h := make([]any, len(hosts))
	for i, x := range hosts {
		h[i] = x
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "HTTPRoute",
		"metadata": map[string]any{"name": name, "namespace": ns},
		"spec":     map[string]any{"hostnames": h},
	}}
	return u
}

func TestHostnamesFree(t *testing.T) {
	lists := map[schema.GroupVersionResource]string{httpRoutes: "HTTPRouteList", claimingRoutes[1]: "GRPCRouteList"}
	dc := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists,
		route("agentkit", "fleet-pulse", "fleet-pulse.dev.sbx.example.com"),
		route("sbx-tom-web", "web", "tom-web.dev.sbx.example.com"),
	)
	mine := func(hosts ...string) *project.Rendered {
		return &project.Rendered{Manifest: "apiVersion: gateway.networking.k8s.io/v1\nkind: HTTPRoute\nmetadata: {name: r}\nspec:\n  hostnames: [" + strings.Join(hosts, ", ") + "]\n"}
	}
	ctx := context.Background()
	if err := hostnamesFree(ctx, dc, "sbx-fleet-pulse", mine("fleet-pulse.dev.sbx.example.com")); err == nil || !strings.Contains(err.Error(), "agentkit/fleet-pulse") {
		t.Fatalf("a hostname another namespace claims: err = %v", err)
	}
	if err := hostnamesFree(ctx, dc, "sbx-tom-web", mine("tom-web.dev.sbx.example.com")); err != nil {
		t.Fatalf("redeploying over its own route: %v", err)
	}
	if err := hostnamesFree(ctx, dc, "sbx-new", mine("new.dev.sbx.example.com")); err != nil {
		t.Fatalf("a free hostname: %v", err)
	}
}
