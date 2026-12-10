package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// Identity is who runs k8scmdr.
type Identity struct {
	Account string
	// User is the session name of an assumed role or the IAM user name,
	// without any @domain: an SSO session tom@example.com becomes tom.
	User string
}

// CallerFromSTS returns the caller's account and user name.
func CallerFromSTS(client *sts.Client) func(context.Context) (Identity, error) {
	return func(ctx context.Context) (Identity, error) {
		out, err := client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
		if err != nil {
			return Identity{}, err
		}
		return identityFromARN(aws.ToString(out.Account), aws.ToString(out.Arn)), nil
	}
}

func identityFromARN(account, arn string) Identity {
	user := arn[strings.LastIndex(arn, "/")+1:]
	user, _, _ = strings.Cut(user, "@")
	return Identity{Account: account, User: user}
}

// ZoneFromRoute53 finds the public hosted zone named exactly zone.
func ZoneFromRoute53(client *route53.Client) func(context.Context, string) (string, error) {
	return func(ctx context.Context, zone string) (string, error) {
		name := strings.TrimSuffix(zone, ".") + "."
		out, err := client.ListHostedZonesByName(ctx, &route53.ListHostedZonesByNameInput{DNSName: &name, MaxItems: aws.Int32(5)})
		if err != nil {
			return "", err
		}
		for _, z := range out.HostedZones {
			if aws.ToString(z.Name) == name && (z.Config == nil || !z.Config.PrivateZone) {
				return strings.TrimPrefix(aws.ToString(z.Id), "/hostedzone/"), nil
			}
		}
		return "", nil
	}
}

// PreflightEC2 dry-runs launching one of the cluster's nodes with its tags.
// It catches tag policies (such as an SCP that denies untagged
// RunInstances), missing permissions and unknown Kubernetes versions in
// seconds, instead of fifteen minutes into an apply. It creates nothing.
func PreflightEC2(cfg aws.Config) func(context.Context, *v1alpha1.Cluster) error {
	return func(ctx context.Context, c *v1alpha1.Cluster) error {
		cfg := cfg.Copy()
		cfg.Region = c.Spec.AWS.Region
		param := fmt.Sprintf("/aws/service/eks/optimized-ami/%s/amazon-linux-2023/arm64/standard/recommended/image_id", c.Spec.EKS.Version)
		p, err := ssm.NewFromConfig(cfg).GetParameter(ctx, &ssm.GetParameterInput{Name: &param})
		if err != nil {
			return fmt.Errorf("finding the EKS %s arm64 AMI in %s (is the version supported?): %w", c.Spec.EKS.Version, cfg.Region, err)
		}
		var tags []ec2types.Tag
		for _, k := range slices.Sorted(maps.Keys(c.Spec.AWS.Tags)) {
			tags = append(tags, ec2types.Tag{Key: aws.String(k), Value: aws.String(c.Spec.AWS.Tags[k])})
		}
		var specs []ec2types.TagSpecification
		for _, rt := range []ec2types.ResourceType{ec2types.ResourceTypeInstance, ec2types.ResourceTypeVolume} {
			specs = append(specs, ec2types.TagSpecification{ResourceType: rt, Tags: tags})
		}
		_, err = ec2.NewFromConfig(cfg).RunInstances(ctx, &ec2.RunInstancesInput{
			DryRun:            aws.Bool(true),
			ImageId:           p.Parameter.Value,
			InstanceType:      ec2types.InstanceType(c.Spec.EKS.NodeGroups[0].InstanceTypes[0]),
			MinCount:          aws.Int32(1),
			MaxCount:          aws.Int32(1),
			TagSpecifications: specs,
		})
		var apiErr smithy.APIError
		switch {
		case errors.As(err, &apiErr) && apiErr.ErrorCode() == "DryRunOperation":
			return nil
		case errors.As(err, &apiErr) && apiErr.ErrorCode() == "UnauthorizedOperation":
			return fmt.Errorf("AWS would refuse to launch nodes with tags %v. An organisation policy may require other tags: "+
				"add them under tags (and requiredTags) in your k8scmdr config. Decode the reason with "+
				"`aws sts decode-authorization-message --encoded-message <msg>`: %w", slices.Sorted(maps.Keys(c.Spec.AWS.Tags)), err)
		case err == nil:
			return errors.New("dry-run RunInstances unexpectedly succeeded")
		default:
			return fmt.Errorf("dry-run RunInstances: %w", err)
		}
	}
}

// PublicIPFromAWS asks checkip.amazonaws.com for the caller's public IPv4.
func PublicIPFromAWS(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://checkip.amazonaws.com", nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return "", err
	}
	ip := strings.TrimSpace(string(body))
	if parsed := net.ParseIP(ip); parsed == nil || parsed.To4() == nil {
		return "", fmt.Errorf("checkip returned %q, not an IPv4 address", ip)
	}
	return ip, nil
}

// LoadBalancersFromAWS waits until no load balancer tagged as made by c's
// Kubernetes remains: the VPN's NLB goes with the teardown's last namespace,
// deleted by EKS's control plane after the teardown can no longer watch.
func LoadBalancersFromAWS(cfg aws.Config) func(context.Context, *v1alpha1.Cluster) error {
	return func(ctx context.Context, c *v1alpha1.Cluster) error {
		client := elbv2.NewFromConfig(cfg, func(o *elbv2.Options) {
			if c.Spec.AWS != nil && c.Spec.AWS.Region != "" {
				o.Region = c.Spec.AWS.Region
			}
		})
		tag := "kubernetes.io/cluster/" + AWSName(c.Name)
		deadline := time.Now().Add(5 * time.Minute)
		for {
			left, err := taggedLoadBalancers(ctx, client, tag)
			if err != nil {
				return err
			}
			if len(left) == 0 {
				return nil
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("load balancers Kubernetes made are still there after 5m: %s", strings.Join(left, ", "))
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(10 * time.Second):
			}
		}
	}
}

func taggedLoadBalancers(ctx context.Context, client *elbv2.Client, tag string) ([]string, error) {
	var arns []string
	names := map[string]string{}
	p := elbv2.NewDescribeLoadBalancersPaginator(client, &elbv2.DescribeLoadBalancersInput{})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, lb := range page.LoadBalancers {
			arns = append(arns, aws.ToString(lb.LoadBalancerArn))
			names[aws.ToString(lb.LoadBalancerArn)] = aws.ToString(lb.LoadBalancerName)
		}
	}
	var left []string
	for chunk := range slices.Chunk(arns, 20) {
		out, err := client.DescribeTags(ctx, &elbv2.DescribeTagsInput{ResourceArns: chunk})
		if err != nil {
			return nil, err
		}
		for _, d := range out.TagDescriptions {
			for _, t := range d.Tags {
				if aws.ToString(t.Key) == tag {
					left = append(left, names[aws.ToString(d.ResourceArn)])
				}
			}
		}
	}
	return left, nil
}
