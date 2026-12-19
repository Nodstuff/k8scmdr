package platform

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	podDNSBegin = "# k8scmdr: sandbox names are the gateway (begin)"
	podDNSEnd   = "# k8scmdr (end)"
)

// PodDNSBlock is the CoreDNS server block that answers every name under
// domain with the gateway's Service, so a pod reaches
// https://dex.<cluster>.<zone> by the same name, and certificate, as a
// laptop on the VPN. gateway is GatewayServiceFQDN.
func PodDNSBlock(domain, gateway string) string {
	return fmt.Sprintf(`%s
%s:53 {
    rewrite stop {
        name regex (.*\.)?%s\.?$ %s
        answer auto
    }
    kubernetes cluster.local
    errors
}
%s
`, podDNSBegin, domain, regexp.QuoteMeta(domain), gateway, podDNSEnd)
}

var podDNSRe = regexp.MustCompile(`(?s)\n?` + regexp.QuoteMeta(podDNSBegin) + `.*?` + regexp.QuoteMeta(podDNSEnd) + `\n?`)

// WithPodDNS returns corefile with k8scmdr's block for domain, replacing any
// earlier one.
func WithPodDNS(corefile, domain, gateway string) string {
	base := strings.TrimRight(podDNSRe.ReplaceAllString(corefile, "\n"), "\n")
	return base + "\n" + PodDNSBlock(domain, gateway)
}

// ensurePodDNS adds the block to the cluster's CoreDNS (kube-system/coredns,
// on EKS and k3s alike), which reloads it within a minute. EKS add-on
// updates keep it (PRESERVE); should the ConfigMap be reset anyway, the next
// bootstrap puts it back.
func ensurePodDNS(ctx context.Context, k kubernetes.Interface, domain, gateway string) error {
	cms := k.CoreV1().ConfigMaps("kube-system")
	cm, err := cms.Get(ctx, "coredns", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil // not CoreDNS; pods resolve sandbox names publicly or not at all
	}
	if err != nil {
		return err
	}
	cur := cm.Data["Corefile"]
	want := WithPodDNS(cur, domain, gateway)
	if want == cur {
		return nil
	}
	cm.Data["Corefile"] = want
	_, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
	return err
}
