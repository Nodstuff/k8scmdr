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
	"github.com/aws/smithy-go"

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
		return nil, fmt.Errorf("reading %s: %w", s.Location(name), err)
	}
	c, err := decode(data)
	if err != nil {
		return nil, fmt.Errorf("%scluster.yaml: %w", s.Location(name), err)
	}
	c.ResourceVersion = aws.ToString(out.ETag)
	return c, nil
}

// conflict is whether err is S3 refusing a conditional request.
func conflict(err error) bool {
	var ae smithy.APIError
	return errors.As(err, &ae) && (ae.ErrorCode() == "PreconditionFailed" || ae.ErrorCode() == "ConditionalRequestConflict")
}

func notImplemented(err error) bool {
	var ae smithy.APIError
	return errors.As(err, &ae) && ae.ErrorCode() == "NotImplemented"
}

// deleteIfUnchanged deletes c's record if its ETag is still the one Get
// read, for a bucket that refuses conditional deletes. Unlike If-Match, it
// leaves a moment between the check and the delete for another run's write.
func (s *S3) deleteIfUnchanged(ctx context.Context, c *v1alpha1.Cluster) error {
	key := aws.String(recordKey(c.Name))
	head, err := s.Client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.Bucket, Key: key})
	var nf *types.NotFound
	if errors.As(err, &nf) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if aws.ToString(head.ETag) != c.ResourceVersion {
		return ErrConflict
	}
	_, err = s.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.Bucket, Key: key})
	return err
}

func (s *S3) Put(ctx context.Context, c *v1alpha1.Cluster) error {
	data, err := encode(c)
	if err != nil {
		return err
	}
	in := &s3.PutObjectInput{
		Bucket:      &s.Bucket,
		Key:         aws.String(recordKey(c.Name)),
		Body:        bytes.NewReader(data),
		ContentType: aws.String("application/yaml"),
	}
	if c.ResourceVersion == "" {
		in.IfNoneMatch = aws.String("*")
	} else {
		in.IfMatch = aws.String(c.ResourceVersion)
	}
	out, err := s.Client.PutObject(ctx, in)
	if conflict(err) {
		return fmt.Errorf("writing %s: %w", s.Location(c.Name), ErrConflict)
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", s.Location(c.Name), err)
	}
	c.ResourceVersion = aws.ToString(out.ETag)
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
	bad := map[string]error{}
	for _, n := range names {
		c, err := s.Get(ctx, n)
		if err != nil {
			bad[s.Location(n)+"cluster.yaml"] = err
			continue
		}
		out = append(out, c)
	}
	if len(bad) > 0 {
		return out, &UnreadableError{Errs: bad}
	}
	return out, nil
}

func (s *S3) Delete(ctx context.Context, c *v1alpha1.Cluster) error {
	name := c.Name
	// The record first, and only if no other run has written it since.
	_, err := s.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.Bucket, Key: aws.String(recordKey(name)), IfMatch: aws.String(c.ResourceVersion)})
	if notImplemented(err) {
		err = s.deleteIfUnchanged(ctx, c)
	}
	if conflict(err) || errors.Is(err, ErrConflict) {
		return fmt.Errorf("deleting %s: %w", s.Location(name), ErrConflict)
	}
	if err != nil {
		return fmt.Errorf("deleting %scluster.yaml: %w", s.Location(name), err)
	}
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
