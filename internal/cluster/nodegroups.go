package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	// Only EKS can set a node group's desired size; Terraform ignores it.
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

type nodeGroupAPI interface {
	eks.ListNodegroupsAPIClient
	eks.DescribeNodegroupAPIClient
	UpdateNodegroupConfig(context.Context, *eks.UpdateNodegroupConfigInput, ...func(*eks.Options)) (*eks.UpdateNodegroupConfigOutput, error)
	DescribeUpdate(context.Context, *eks.DescribeUpdateInput, ...func(*eks.Options)) (*eks.DescribeUpdateOutput, error)
}

// NodeGroupsFromEKS moves each existing node group's desired size into its
// spec's min..max. The EKS module ignores desired size once a group exists
// (an autoscaler owns it), so without this raising min past the current size
// fails with "Minimum capacity can't be greater than desired size".
func NodeGroupsFromEKS(cfg aws.Config) func(context.Context, *v1alpha1.Cluster, io.Writer) error {
	return func(ctx context.Context, c *v1alpha1.Cluster, log io.Writer) error {
		client := eks.NewFromConfig(cfg, func(o *eks.Options) { o.Region = c.Spec.AWS.Region })
		return resizeNodeGroups(ctx, client, c, log, 15*time.Minute, 10*time.Second)
	}
}

func resizeNodeGroups(ctx context.Context, client nodeGroupAPI, c *v1alpha1.Cluster, log io.Writer, wait, poll time.Duration) error {
	cluster := AWSName(c.Name)
	var names []string
	p := eks.NewListNodegroupsPaginator(client, &eks.ListNodegroupsInput{ClusterName: &cluster})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		// A first apply that failed before EKS made the cluster leaves
		// nothing to resize, and the rerun must reach Terraform.
		var notFound *ekstypes.ResourceNotFoundException
		if errors.As(err, &notFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("listing node groups: %w", err)
		}
		names = append(names, page.Nodegroups...)
	}
	for _, g := range c.Spec.EKS.NodeGroups {
		// Terraform names a group <name>-<26 hex>; a group being replaced
		// has two.
		re := regexp.MustCompile("^" + regexp.QuoteMeta(g.Name) + "-[0-9a-f]{26}$")
		for _, name := range names {
			if !re.MatchString(name) {
				continue
			}
			out, err := client.DescribeNodegroup(ctx, &eks.DescribeNodegroupInput{ClusterName: &cluster, NodegroupName: &name})
			if err != nil {
				return fmt.Errorf("node group %s: %w", g.Name, err)
			}
			sc := out.Nodegroup.ScalingConfig
			if sc == nil || sc.DesiredSize == nil {
				return fmt.Errorf("node group %s: EKS reported no desired size", g.Name)
			}
			have := *sc.DesiredSize
			want := min(max(have, g.Min), g.Max)
			if want == have {
				continue
			}
			fmt.Fprintf(log, "node group %s: %d → %d nodes, for min %d and max %d\n", g.Name, have, want, g.Min, g.Max)
			up, err := client.UpdateNodegroupConfig(ctx, &eks.UpdateNodegroupConfigInput{
				ClusterName:   &cluster,
				NodegroupName: &name,
				ScalingConfig: &ekstypes.NodegroupScalingConfig{MinSize: aws.Int32(g.Min), MaxSize: aws.Int32(g.Max), DesiredSize: aws.Int32(want)},
			})
			if err != nil {
				return fmt.Errorf("resizing node group %s: %w", g.Name, err)
			}
			if up.Update == nil {
				return fmt.Errorf("resizing node group %s: EKS returned no update to wait for", g.Name)
			}
			// Terraform's own update of the group would be refused while
			// this one runs.
			if err := waitForUpdate(ctx, client, cluster, name, aws.ToString(up.Update.Id), wait, poll); err != nil {
				return fmt.Errorf("resizing node group %s: %w", g.Name, err)
			}
		}
	}
	return nil
}

func waitForUpdate(ctx context.Context, client nodeGroupAPI, cluster, group, id string, wait, poll time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		out, err := client.DescribeUpdate(ctx, &eks.DescribeUpdateInput{Name: &cluster, NodegroupName: &group, UpdateId: &id})
		if err != nil {
			return err
		}
		switch out.Update.Status {
		case ekstypes.UpdateStatusSuccessful:
			return nil
		case ekstypes.UpdateStatusFailed, ekstypes.UpdateStatusCancelled:
			return fmt.Errorf("EKS update %s %s: %v", id, out.Update.Status, out.Update.Errors)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("EKS update %s still %s after %s", id, out.Update.Status, wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}
