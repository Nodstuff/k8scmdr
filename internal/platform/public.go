package platform

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	r53types "github.com/aws/aws-sdk-go-v2/service/route53/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// Records keeps the public DNS records k8scmdr owns in a zone.
type Records interface {
	// Sync makes each name in want a CNAME to its target in zoneID, and
	// deletes the names in owned that want no longer has. It never touches
	// a name outside want and owned.
	Sync(ctx context.Context, zoneID string, want map[string]string, owned []string) error
}

// route53API is the part of the Route53 client Route53Records uses.
type route53API interface {
	ChangeResourceRecordSets(context.Context, *route53.ChangeResourceRecordSetsInput, ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error)
	ListResourceRecordSets(context.Context, *route53.ListResourceRecordSetsInput, ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error)
}

// Route53Records is Records on Route53.
type Route53Records struct{ Client route53API }

// publicTTL is short so a load balancer replaced by `cluster up` is found
// again within a minute.
const publicTTL = 60

func (r Route53Records) Sync(ctx context.Context, zoneID string, want map[string]string, owned []string) error {
	var changes []r53types.Change
	for _, name := range slices.Sorted(maps.Keys(want)) {
		changes = append(changes, r53types.Change{
			Action: r53types.ChangeActionUpsert,
			ResourceRecordSet: &r53types.ResourceRecordSet{
				Name: aws.String(name), Type: r53types.RRTypeCname, TTL: aws.Int64(publicTTL),
				ResourceRecords: []r53types.ResourceRecord{{Value: aws.String(want[name])}},
			},
		})
	}
	for _, name := range owned {
		if _, keep := want[name]; keep {
			continue
		}
		// A delete must name the record exactly as it is.
		rs, err := r.cname(ctx, zoneID, name)
		if err != nil {
			return err
		}
		if rs != nil {
			changes = append(changes, r53types.Change{Action: r53types.ChangeActionDelete, ResourceRecordSet: rs})
		}
	}
	if len(changes) == 0 {
		return nil
	}
	_, err := r.Client.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{
		HostedZoneId: aws.String(zoneID),
		ChangeBatch:  &r53types.ChangeBatch{Comment: aws.String("k8scmdr spec.gateway.public"), Changes: changes},
	})
	return err
}

// cname is name's CNAME record in zoneID, or nil if it has none.
func (r Route53Records) cname(ctx context.Context, zoneID, name string) (*r53types.ResourceRecordSet, error) {
	out, err := r.Client.ListResourceRecordSets(ctx, &route53.ListResourceRecordSetsInput{
		HostedZoneId: aws.String(zoneID), StartRecordName: aws.String(name),
		StartRecordType: r53types.RRTypeCname, MaxItems: aws.Int32(1),
	})
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", name, err)
	}
	for _, rs := range out.ResourceRecordSets {
		if rs.Type == r53types.RRTypeCname && strings.TrimSuffix(aws.ToString(rs.Name), ".") == strings.TrimSuffix(name, ".") {
			return &rs, nil
		}
	}
	return nil, nil
}

// publicNames are the DNS names spec.gateway.public serves, sorted.
func publicNames(c *v1alpha1.Cluster) []string {
	g := c.Spec.Gateway
	if g == nil || g.Public == nil {
		return nil
	}
	var names []string
	for _, h := range g.Public.Hostnames {
		names = append(names, h.Name+"."+c.Name+"."+c.Spec.DNS.Zone)
	}
	slices.Sort(names)
	return names
}

// syncPublicDNS points spec.gateway.public's names at the public load
// balancer, removes the names k8scmdr made before that the spec dropped,
// and records what it owns in c.Status.PublicRecords.
func (f ForClusters) syncPublicDNS(ctx context.Context, k kubernetes.Interface, c *v1alpha1.Cluster, wait time.Duration) error {
	names := publicNames(c)
	if len(names) == 0 && len(c.Status.PublicRecords) == 0 {
		return nil
	}
	if f.Records == nil {
		return errors.New("no DNS client to manage spec.gateway.public's records")
	}
	want := map[string]string{}
	if len(names) > 0 {
		start := time.Now()
		fmt.Fprintf(f.log(), "platform: waiting for the public load balancer…\n")
		target, err := publicAddress(ctx, k, wait)
		if err != nil {
			return err
		}
		fmt.Fprintf(f.log(), "platform: public load balancer %s (%s)\n", target, time.Since(start).Round(time.Second))
		for _, n := range names {
			want[n] = target
		}
	}
	if err := f.Records.Sync(ctx, c.Status.HostedZoneID, want, c.Status.PublicRecords); err != nil {
		return fmt.Errorf("public DNS records: %w", err)
	}
	c.Status.PublicRecords = names
	for _, n := range names {
		fmt.Fprintf(f.log(), "platform: public: https://%s\n", n)
	}
	return nil
}

// publicAddress is the public load balancer's DNS name, once AWS gives it one.
func publicAddress(ctx context.Context, k kubernetes.Interface, wait time.Duration) (string, error) {
	deadline := time.Now().Add(wait)
	for {
		svc, err := k.CoreV1().Services(Namespace).Get(ctx, PublicService, metav1.GetOptions{})
		if err != nil {
			return "", fmt.Errorf("the public load balancer's Service: %w", err)
		}
		for _, in := range svc.Status.LoadBalancer.Ingress {
			if in.Hostname != "" {
				return in.Hostname, nil
			}
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("the Service %s/%s has no load balancer address after %s; see `kubectl -n %s describe service %s`", Namespace, PublicService, wait, Namespace, PublicService)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}
