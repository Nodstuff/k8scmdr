package connect

import (
	"context"
	"net"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
)

func TestRealHost(t *testing.T) {
	g := Gateway{Domain: "dev.sbx.example.com", Cluster: "dev"}
	for in, want := range map[string]string{
		"hello.dev.localhost:8080":       "hello.dev.sbx.example.com",
		"HELLO.dev.localhost":            "hello.dev.sbx.example.com",
		"a.b.dev.localhost:8080":         "a.b.dev.sbx.example.com",
		"hello.dev.sbx.example.com:8080": "hello.dev.sbx.example.com",
		"hello.other.localhost:8080":     "",
		"dev.localhost:8080":             "",
		"localhost:8080":                 "",
	} {
		got, ok := g.realHost(in)
		if got != want || ok != (want != "") {
			t.Errorf("realHost(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

func TestFindGateway(t *testing.T) {
	gw := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"kind":       "Gateway",
		"metadata":   map[string]any{"name": "sandboxes", "namespace": "k8scmdr-system"},
		"spec": map[string]any{"listeners": []any{
			map[string]any{"name": "http", "hostname": "*.dev-euw2.sbx.example.com"},
		}},
	}}
	d := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gatewayGVR: "GatewayList"})
	if _, err := d.Resource(gatewayGVR).Namespace("k8scmdr-system").Create(context.Background(), gw, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := FindGateway(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if got.Domain != "dev-euw2.sbx.example.com" || got.Cluster != "dev-euw2" {
		t.Fatalf("got %+v", got)
	}
	if h := got.LocalHost("hello"); h != "hello.dev-euw2.localhost" {
		t.Fatalf("LocalHost = %s", h)
	}
}

func TestListenFallsBackOnlyWhenAllowed(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	addr := taken.Addr().String()
	if _, err := listen(addr, false); err == nil {
		t.Fatal("a chosen port that is taken must fail")
	}
	ln, err := listen(addr, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if ln.Addr().String() == addr {
		t.Fatalf("listened on the taken port %s", addr)
	}
}
