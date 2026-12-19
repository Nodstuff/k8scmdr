package state

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// fakeS3 is the part of S3 the store uses, conditional requests included.
type fakeS3 struct {
	mu   sync.Mutex
	objs map[string]string // key → body
	tags map[string]string // key → ETag
	n    int
	// noConditionalDelete answers a DELETE with If-Match as a bucket that
	// does not support it would.
	noConditionalDelete bool
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	fail := func(status int, code string) {
		w.WriteHeader(status)
		fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		type content struct{ Key string }
		var out struct {
			XMLName     xml.Name `xml:"ListBucketResult"`
			IsTruncated bool
			Contents    []content
		}
		for k := range f.objs {
			if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
				out.Contents = append(out.Contents, content{k})
			}
		}
		sort.Slice(out.Contents, func(i, j int) bool { return out.Contents[i].Key < out.Contents[j].Key })
		_ = xml.NewEncoder(w).Encode(out)
	case r.Method == http.MethodGet:
		body, ok := f.objs[key]
		if !ok {
			fail(http.StatusNotFound, "NoSuchKey")
			return
		}
		w.Header().Set("ETag", f.tags[key])
		_, _ = io.WriteString(w, body)
	case r.Method == http.MethodPut:
		_, exists := f.objs[key]
		if m := r.Header.Get("If-Match"); m != "" && m != f.tags[key] || r.Header.Get("If-None-Match") == "*" && exists {
			fail(http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		body, _ := io.ReadAll(r.Body)
		f.n++
		f.objs[key], f.tags[key] = string(body), fmt.Sprintf(`"%d"`, f.n)
		w.Header().Set("ETag", f.tags[key])
	case r.Method == http.MethodHead:
		if _, ok := f.objs[key]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", f.tags[key])
	case r.Method == http.MethodDelete:
		if r.Header.Get("If-Match") != "" && f.noConditionalDelete {
			fail(http.StatusNotImplemented, "NotImplemented")
			return
		}
		if m := r.Header.Get("If-Match"); m != "" && m != f.tags[key] {
			fail(http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		delete(f.objs, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		fail(http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

func newS3(t *testing.T) (*S3, *fakeS3) {
	f := &fakeS3{objs: map[string]string{}, tags: map[string]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	client := s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(srv.URL),
		UsePathStyle: true,
		Credentials:  aws.AnonymousCredentials{},
	})
	return &S3{Client: client, Bucket: "bucket"}, f
}

func record(name string) *v1alpha1.Cluster {
	c := &v1alpha1.Cluster{}
	c.Name = name
	c.Spec.Provider = v1alpha1.ClusterProviderEKS
	return c
}

// Two runs that read the same record cannot both write it, and a run
// cannot create a record another run already made.
func TestS3WritesAreConditional(t *testing.T) {
	ctx := context.Background()
	s, f := newS3(t)
	first, second := record("dev"), record("dev")
	if err := s.Put(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, second); !errors.Is(err, ErrConflict) {
		t.Fatalf("second create: err = %v, want ErrConflict", err)
	}
	a, _ := s.Get(ctx, "dev")
	b, _ := s.Get(ctx, "dev")
	if err := s.Put(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, b); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale write: err = %v, want ErrConflict", err)
	}
	if err := s.Delete(ctx, b); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale delete: err = %v, want ErrConflict", err)
	}
	if strings.Contains(f.objs["clusters/dev/cluster.yaml"], "resourceVersion") {
		t.Fatalf("the ETag leaked into the record:\n%s", f.objs["clusters/dev/cluster.yaml"])
	}
	f.objs["clusters/dev/terraform.tfstate"] = "{}"
	if err := s.Put(ctx, a); err != nil { // a's version is the latest again
		t.Fatal(err)
	}
	if err := s.Delete(ctx, a); err != nil {
		t.Fatal(err)
	}
	if len(f.objs) != 0 {
		t.Fatalf("left %v", f.objs)
	}
}

// A bucket that refuses conditional deletes still gets a delete that stops
// when another run has written the record since this one read it.
func TestS3DeleteWithoutConditionalDeletes(t *testing.T) {
	ctx := context.Background()
	s, f := newS3(t)
	f.noConditionalDelete = true
	if err := s.Put(ctx, record("dev")); err != nil {
		t.Fatal(err)
	}
	a, _ := s.Get(ctx, "dev")
	b, _ := s.Get(ctx, "dev")
	if err := s.Put(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, b); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale delete: err = %v, want ErrConflict", err)
	}
	if err := s.Delete(ctx, a); err != nil {
		t.Fatal(err)
	}
	if len(f.objs) != 0 {
		t.Fatalf("left %v", f.objs)
	}
}

// A field this k8scmdr has removed, or one a newer k8scmdr added, does not
// stop the record being read: a removed one would otherwise lock every
// command out of the cluster, down included.
func TestDecodeSkipsUnknownFields(t *testing.T) {
	c, err := decode([]byte("metadata: {name: dev}\nspec: {provider: eks, addons: [metrics-server]}\n"))
	if err != nil || c.Name != "dev" || c.Spec.Provider != v1alpha1.ClusterProviderEKS {
		t.Fatalf("c = %+v, err = %v", c, err)
	}
}

// One unreadable record does not hide the others.
func TestS3ListSkipsUnreadableRecords(t *testing.T) {
	ctx := context.Background()
	s, f := newS3(t)
	for _, n := range []string{"a", "c"} {
		if err := s.Put(ctx, record(n)); err != nil {
			t.Fatal(err)
		}
	}
	f.objs["clusters/b/cluster.yaml"] = "spec: [\n"
	got, err := s.List(ctx)
	var bad *UnreadableError
	if !errors.As(err, &bad) || !strings.Contains(err.Error(), "s3://bucket/clusters/b/cluster.yaml") {
		t.Fatalf("err = %v, want an UnreadableError naming b's record", err)
	}
	if len(got) != 2 || got[0].Name != "a" || got[1].Name != "c" {
		t.Fatalf("got %d records, want a and c", len(got))
	}
}
