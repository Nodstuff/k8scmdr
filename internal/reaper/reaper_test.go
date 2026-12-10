package reaper

import (
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/internal/sandbox"
)

func ns(name, sbx, expires string) corev1.Namespace {
	n := corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{}}}
	if sbx != "" {
		n.Labels[sandbox.LabelSandbox] = sbx
	}
	if expires != "" {
		n.Annotations = map[string]string{sandbox.AnnotationExpiresAt: expires}
	}
	return n
}

func TestDue(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	got := Due([]corev1.Namespace{
		ns("sbx-late", "late", "2026-12-09T11:59:00Z"),
		ns("sbx-early", "early", "2026-12-09T10:00:00Z"),
		ns("sbx-now", "now", "2026-12-09T12:00:00Z"),
		ns("sbx-future", "future", "2026-12-09T12:00:01Z"),
		ns("sbx-forever", "forever", ""),
		ns("sbx-garbage", "garbage", "tomorrow"),
		ns("other", "", "2026-12-01T00:00:00Z"),
	}, now)
	want := []string{"early", "late", "now"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Due = %v, want %v", got, want)
	}
}
