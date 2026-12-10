package state

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// S3 is a Store in an S3 bucket.
type S3 struct {
	Client *s3.Client
	Bucket string
}

func (s *S3) Get(ctx context.Context, name string) (*v1alpha1.Cluster, error) {
	out, err := s.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: aws.String(recordKey(name))})
	if err != nil {
		var nsk *types.NoSuchKey
		if errors.As(err, &nsk) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("reading %s: %w", s.Location(name), err)
	}
	defer out.Body.Close()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, err
	}
	return decode(data)
}

func (s *S3) Put(ctx context.Context, c *v1alpha1.Cluster) error {
	data, err := encode(c)
	if err != nil {
		return err
	}
	_, err = s.Client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      &s.Bucket,
		Key:         aws.String(recordKey(c.Name)),
		Body:        bytes.NewReader(data),
		ContentType: aws.String("application/yaml"),
	})
	if err != nil {
		return fmt.Errorf("writing %s: %w", s.Location(c.Name), err)
	}
	return nil
}

func (s *S3) List(ctx context.Context) ([]*v1alpha1.Cluster, error) {
	var names []string
	p := s3.NewListObjectsV2Paginator(s.Client, &s3.ListObjectsV2Input{Bucket: &s.Bucket, Prefix: aws.String("clusters/")})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing s3://%s/clusters/: %w", s.Bucket, err)
		}
		for _, o := range page.Contents {
			if k := aws.ToString(o.Key); strings.HasSuffix(k, "/cluster.yaml") {
				names = append(names, nameFromRecordKey(k))
			}
		}
	}
	sort.Strings(names)
	out := make([]*v1alpha1.Cluster, 0, len(names))
	for _, n := range names {
		c, err := s.Get(ctx, n)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func (s *S3) Delete(ctx context.Context, name string) error {
	p := s3.NewListObjectsV2Paginator(s.Client, &s3.ListObjectsV2Input{Bucket: &s.Bucket, Prefix: aws.String(prefix(name))})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("listing %s: %w", s.Location(name), err)
		}
		for _, o := range page.Contents {
			if _, err := s.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.Bucket, Key: o.Key}); err != nil {
				return fmt.Errorf("deleting s3://%s/%s: %w", s.Bucket, aws.ToString(o.Key), err)
			}
		}
	}
	return nil
}

func (s *S3) Location(name string) string     { return "s3://" + s.Bucket + "/" + prefix(name) }
func (s *S3) TerraformKey(name string) string { return terraformKey(name) }
