package kube

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
)

func TestResolvePicksReadyPodAndNamedPort(t *testing.T) {
	sel := map[string]string{"app": "zot"}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "zot", Namespace: "ns"},
		Spec: corev1.ServiceSpec{Selector: sel, Ports: []corev1.ServicePort{
			{Port: 5000, TargetPort: intstr.FromString("zot")},
		}},
	}
	pod := func(name string, isReady bool) *corev1.Pod {
		st := corev1.ConditionFalse
		if isReady {
			st = corev1.ConditionTrue
		}
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: sel},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "zot", Ports: []corev1.ContainerPort{{Name: "zot", ContainerPort: 5000}},
			}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: st}}},
		}
	}
	k := fake.NewClientset(svc, pod("zot-a", false), pod("zot-b", true))
	name, port, err := resolve(context.Background(), k, "ns", "zot", 5000)
	if err != nil {
		t.Fatal(err)
	}
	if name != "zot-b" || port != 5000 {
		t.Fatalf("got %s:%d", name, port)
	}
	if _, _, err := resolve(context.Background(), k, "ns", "zot", 80); err == nil {
		t.Fatal("want an error for a port the service lacks")
	}
}

func TestContainerPortNumericTarget(t *testing.T) {
	if p, ok := containerPort(&corev1.Pod{}, intstr.FromInt32(10080), 80); !ok || p != 10080 {
		t.Fatalf("got %d %v", p, ok)
	}
	if p, ok := containerPort(&corev1.Pod{}, intstr.IntOrString{}, 80); !ok || p != 80 {
		t.Fatalf("unset target: got %d %v", p, ok)
	}
}
