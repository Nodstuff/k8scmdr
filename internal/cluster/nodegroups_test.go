package cluster

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

type fakeEKS struct {
	desired  map[string]int32 // node group name → desired size; nil: no EKS cluster
	statuses []ekstypes.UpdateStatus
	updates  []ekstypes.NodegroupScalingConfig
}

func (f *fakeEKS) ListNodegroups(context.Context, *eks.ListNodegroupsInput, ...func(*eks.Options)) (*eks.ListNodegroupsOutput, error) {
	if f.desired == nil {
		return nil, &ekstypes.ResourceNotFoundException{Message: aws.String("No cluster found for name: k8scmdr-ci.")}
	}
	out := &eks.ListNodegroupsOutput{}
	for n := range f.desired {
		out.Nodegroups = append(out.Nodegroups, n)
	}
	return out, nil
}

func (f *fakeEKS) DescribeNodegroup(_ context.Context, in *eks.DescribeNodegroupInput, _ ...func(*eks.Options)) (*eks.DescribeNodegroupOutput, error) {
	return &eks.DescribeNodegroupOutput{Nodegroup: &ekstypes.Nodegroup{
		ScalingConfig: &ekstypes.NodegroupScalingConfig{DesiredSize: aws.Int32(f.desired[*in.NodegroupName])},
	}}, nil
}

func (f *fakeEKS) UpdateNodegroupConfig(_ context.Context, in *eks.UpdateNodegroupConfigInput, _ ...func(*eks.Options)) (*eks.UpdateNodegroupConfigOutput, error) {
	f.updates = append(f.updates, *in.ScalingConfig)
	return &eks.UpdateNodegroupConfigOutput{Update: &ekstypes.Update{Id: aws.String("u1")}}, nil
}

func (f *fakeEKS) DescribeUpdate(context.Context, *eks.DescribeUpdateInput, ...func(*eks.Options)) (*eks.DescribeUpdateOutput, error) {
	s := f.statuses[0]
	if len(f.statuses) > 1 {
		f.statuses = f.statuses[1:]
	}
	return &eks.DescribeUpdateOutput{Update: &ekstypes.Update{Status: s}}, nil
}

func TestResizeNodeGroups(t *testing.T) {
	const runners = "runners-e11596d751f43956544d00caf8"
	cases := []struct {
		name     string
		desired  map[string]int32
		min, max int32
		statuses []ekstypes.UpdateStatus
		want     []int32 // desired sizes sent, in order
		wantErr  string
	}{
		{"min raised past the current size", map[string]int32{runners: 1}, 4, 6, []ekstypes.UpdateStatus{ekstypes.UpdateStatusInProgress, ekstypes.UpdateStatusSuccessful}, []int32{4}, ""},
		{"max lowered below the current size", map[string]int32{runners: 5}, 1, 3, []ekstypes.UpdateStatus{ekstypes.UpdateStatusSuccessful}, []int32{3}, ""},
		{"already in range", map[string]int32{runners: 2}, 1, 6, nil, nil, ""},
		{"new group, not created yet", map[string]int32{}, 4, 6, nil, nil, ""},
		{"no EKS cluster yet: a first apply failed before it", nil, 4, 6, nil, nil, ""},
		{"a group whose name only starts the same", map[string]int32{"runners-big-e11596d751f43956544d00caf8": 1}, 4, 6, nil, nil, ""},
		{"the update fails", map[string]int32{runners: 1}, 4, 6, []ekstypes.UpdateStatus{ekstypes.UpdateStatusFailed}, []int32{4}, "Failed"},
		{"the update never finishes", map[string]int32{runners: 1}, 4, 6, []ekstypes.UpdateStatus{ekstypes.UpdateStatusInProgress}, []int32{4}, "still InProgress"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeEKS{desired: tc.desired, statuses: tc.statuses}
			c := &v1alpha1.Cluster{}
			c.Name = "ci"
			c.Spec.EKS = &v1alpha1.EKSSpec{NodeGroups: []v1alpha1.NodeGroup{{Name: "runners", Min: tc.min, Max: tc.max}}}
			err := resizeNodeGroups(context.Background(), f, c, io.Discard, 20*time.Millisecond, time.Millisecond)
			if tc.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
			}
			var got []int32
			for _, u := range f.updates {
				if *u.MinSize != tc.min || *u.MaxSize != tc.max {
					t.Errorf("sent min %d max %d, want the spec's %d and %d", *u.MinSize, *u.MaxSize, tc.min, tc.max)
				}
				got = append(got, *u.DesiredSize)
			}
			if len(got) != len(tc.want) || (len(got) > 0 && got[0] != tc.want[0]) {
				t.Fatalf("desired sizes sent = %v, want %v", got, tc.want)
			}
		})
	}
}
