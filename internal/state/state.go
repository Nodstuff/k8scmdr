// Package state keeps the record of every Cluster k8scmdr manages. Records
// live outside the clusters, next to their Terraform state, so the inventory
// is readable from any laptop even when a cluster is broken:
//
//	s3://<bucket>/clusters/<name>/cluster.yaml       spec + status
//	s3://<bucket>/clusters/<name>/terraform.tfstate  owned by Terraform
package state

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// ErrNotFound means no record exists for the cluster.
var ErrNotFound = errors.New("not found")

// ErrConflict means the record changed, or was created, after this run read
// it: another k8scmdr run is working on the same cluster.
var ErrConflict = errors.New("the record changed since this run read it; another k8scmdr run may be working on the cluster: check `k8scmdr cluster ls`, then run the command again")

// AnnotationWrittenBy is the version of k8scmdr that last wrote a record.
const AnnotationWrittenBy = "k8scmdr.dev/written-by"

// Store reads and writes Cluster records. Writes are conditional on the
// record being unchanged since it was read, which Get records in the
// Cluster's ResourceVersion.
type Store interface {
	// Get returns the cluster's record, or ErrNotFound.
	Get(ctx context.Context, name string) (*v1alpha1.Cluster, error)
	// Put writes the cluster's record, spec and status together, and sets
	// c.ResourceVersion to the new version. It returns ErrConflict when
	// c.ResourceVersion is empty and a record exists, or is set and the
	// record is no longer that version.
	Put(ctx context.Context, c *v1alpha1.Cluster) error
	// List returns every readable cluster record, sorted by name. If some
	// cannot be read it returns the rest with an *UnreadableError.
	List(ctx context.Context) ([]*v1alpha1.Cluster, error)
	// Delete removes everything under the cluster's prefix, Terraform state
	// included, or returns ErrConflict if the record is no longer the
	// version in c.ResourceVersion. Call it only after the infrastructure
	// is destroyed.
	Delete(ctx context.Context, c *v1alpha1.Cluster) error
	// Location describes where a cluster's records live, for display.
	Location(name string) string
	// TerraformKey is the object key for the cluster's Terraform state.
	TerraformKey(name string) string
}

// UnreadableError names the records List could not read.
type UnreadableError struct {
	Errs map[string]error // by record location
}

func (e *UnreadableError) Error() string {
	keys := make([]string, 0, len(e.Errs))
	for k := range e.Errs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	msgs := make([]string, 0, len(keys))
	for _, k := range keys {
		msgs = append(msgs, fmt.Sprintf("%s: %v", k, e.Errs[k]))
	}
	return "skipped records that cannot be read: " + strings.Join(msgs, "; ")
}

func prefix(name string) string       { return "clusters/" + name + "/" }
func recordKey(name string) string    { return prefix(name) + "cluster.yaml" }
func terraformKey(name string) string { return prefix(name) + "terraform.tfstate" }
func nameFromRecordKey(k string) string {
	return strings.TrimSuffix(strings.TrimPrefix(k, "clusters/"), "/cluster.yaml")
}

func encode(c *v1alpha1.Cluster) ([]byte, error) {
	out := c.DeepCopy()
	out.APIVersion = v1alpha1.GroupVersion.String()
	out.Kind = "Cluster"
	out.ResourceVersion = "" // the store's, not the record's
	return yaml.Marshal(out)
}

// decode is strict: a field this k8scmdr does not know would be lost when
// it writes the record back.
func decode(data []byte) (*v1alpha1.Cluster, error) {
	var c v1alpha1.Cluster
	err := yaml.UnmarshalStrict(data, &c)
	if err == nil {
		return &c, nil
	}
	var meta struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if yaml.Unmarshal(data, &meta) == nil {
		if v := meta.Metadata.Annotations[AnnotationWrittenBy]; v != "" {
			return nil, fmt.Errorf("%w; k8scmdr %s wrote it, so upgrade k8scmdr to that version or later", err, v)
		}
	}
	return nil, fmt.Errorf("%w; a newer k8scmdr may have written it, so try upgrading k8scmdr", err)
}

// Memory is an in-memory Store for tests.
type Memory struct {
	mu   sync.Mutex
	objs map[string]memObj
	n    int
}

type memObj struct {
	data    []byte
	version string
}

// NewMemory returns an empty in-memory Store.
func NewMemory() *Memory { return &Memory{objs: map[string]memObj{}} }

func (m *Memory) Get(_ context.Context, name string) (*v1alpha1.Cluster, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[recordKey(name)]
	if !ok {
		return nil, ErrNotFound
	}
	c, err := decode(o.data)
	if err != nil {
		return nil, err
	}
	c.ResourceVersion = o.version
	return c, nil
}

func (m *Memory) Put(_ context.Context, c *v1alpha1.Cluster) error {
	data, err := encode(c)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objs[recordKey(c.Name)].version != c.ResourceVersion {
		return ErrConflict
	}
	m.n++
	o := memObj{data: data, version: fmt.Sprint(m.n)}
	m.objs[recordKey(c.Name)] = o
	c.ResourceVersion = o.version
	return nil
}

// PutRaw stores data as name's record as it is, for tests of records this
// k8scmdr did not write.
func (m *Memory) PutRaw(name string, data []byte) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.n++
	m.objs[recordKey(name)] = memObj{data: data, version: fmt.Sprint(m.n)}
}

func (m *Memory) List(_ context.Context) ([]*v1alpha1.Cluster, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*v1alpha1.Cluster
	bad := map[string]error{}
	for k, o := range m.objs {
		if !strings.HasSuffix(k, "/cluster.yaml") {
			continue
		}
		c, err := decode(o.data)
		if err != nil {
			bad["memory://"+k] = err
			continue
		}
		c.ResourceVersion = o.version
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(bad) > 0 {
		return out, &UnreadableError{Errs: bad}
	}
	return out, nil
}

func (m *Memory) Delete(_ context.Context, c *v1alpha1.Cluster) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objs[recordKey(c.Name)].version != c.ResourceVersion {
		return ErrConflict
	}
	for k := range m.objs {
		if strings.HasPrefix(k, prefix(c.Name)) {
			delete(m.objs, k)
		}
	}
	return nil
}

func (m *Memory) Location(name string) string     { return "memory://" + prefix(name) }
func (m *Memory) TerraformKey(name string) string { return terraformKey(name) }
