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
	"sort"
	"strings"
	"sync"

	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// ErrNotFound means no record exists for the cluster.
var ErrNotFound = errors.New("not found")

// Store reads and writes Cluster records.
type Store interface {
	// Get returns the cluster's record, or ErrNotFound.
	Get(ctx context.Context, name string) (*v1alpha1.Cluster, error)
	// Put writes the cluster's record, spec and status together.
	Put(ctx context.Context, c *v1alpha1.Cluster) error
	// List returns every cluster record, sorted by name.
	List(ctx context.Context) ([]*v1alpha1.Cluster, error)
	// Delete removes everything under the cluster's prefix, Terraform state
	// included. Call it only after the infrastructure is destroyed.
	Delete(ctx context.Context, name string) error
	// Location describes where a cluster's records live, for display.
	Location(name string) string
	// TerraformKey is the object key for the cluster's Terraform state.
	TerraformKey(name string) string
}

func prefix(name string) string       { return "clusters/" + name + "/" }
func recordKey(name string) string    { return prefix(name) + "cluster.yaml" }
func terraformKey(name string) string { return prefix(name) + "terraform.tfstate" }
func nameFromRecordKey(k string) string {
	return strings.TrimSuffix(strings.TrimPrefix(k, "clusters/"), "/cluster.yaml")
}

func encode(c *v1alpha1.Cluster) ([]byte, error) {
	c.APIVersion = v1alpha1.GroupVersion.String()
	c.Kind = "Cluster"
	return yaml.Marshal(c)
}

func decode(data []byte) (*v1alpha1.Cluster, error) {
	var c v1alpha1.Cluster
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// Memory is an in-memory Store for tests.
type Memory struct {
	mu   sync.Mutex
	objs map[string][]byte
}

// NewMemory returns an empty in-memory Store.
func NewMemory() *Memory { return &Memory{objs: map[string][]byte{}} }

func (m *Memory) Get(_ context.Context, name string) (*v1alpha1.Cluster, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objs[recordKey(name)]
	if !ok {
		return nil, ErrNotFound
	}
	return decode(data)
}

func (m *Memory) Put(_ context.Context, c *v1alpha1.Cluster) error {
	data, err := encode(c)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objs[recordKey(c.Name)] = data
	return nil
}

func (m *Memory) List(_ context.Context) ([]*v1alpha1.Cluster, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*v1alpha1.Cluster
	for k, data := range m.objs {
		if !strings.HasSuffix(k, "/cluster.yaml") {
			continue
		}
		c, err := decode(data)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Memory) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.objs {
		if strings.HasPrefix(k, prefix(name)) {
			delete(m.objs, k)
		}
	}
	return nil
}

func (m *Memory) Location(name string) string     { return "memory://" + prefix(name) }
func (m *Memory) TerraformKey(name string) string { return terraformKey(name) }
