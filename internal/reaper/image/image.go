// Package image carries the reaper's linux/arm64 binary inside k8scmdr and
// installs it on a cluster: it pushes a one-layer image to the cluster's own
// registry through a port-forward, so it needs neither a public registry nor
// the VPN, then installs the k8scmdr-reaper chart. The reaper therefore
// always matches the k8scmdr that installed it.
//
// `make build` puts the binary in bin/; a plain `go build` leaves it out,
// and Install then says so.
package image

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/core"
	"github.com/Nodstuff/k8scmdr/internal/kube"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

//go:embed all:bin
var binFS embed.FS

//go:embed chart chart/templates/*.yaml
var chartFS embed.FS

// BinaryName is the gzipped reaper binary's name in bin/.
const BinaryName = "k8scmdr-reaper.gz"

// Repository is the reaper's repository in the cluster's registry.
const Repository = "k8scmdr/reaper"

// Release is the reaper's Helm release, in platform.Namespace.
const Release = "k8scmdr-reaper"

// ErrMissing means this k8scmdr was built without the reaper.
var ErrMissing = errors.New("this k8scmdr was built without the reaper; build it with `make build`")

// Binary returns the reaper's linux/arm64 binary.
func Binary() ([]byte, error) {
	gz, err := binFS.ReadFile("bin/" + BinaryName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, err
	}
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

// Image wraps bin in a one-layer linux/arm64 image that runs it as an
// unprivileged user. Its tag is the binary's digest, so a new reaper is a
// new tag and an unchanged one is not pushed again.
func Image(bin []byte) (v1.Image, string, error) {
	var tb bytes.Buffer
	tw := tar.NewWriter(&tb)
	hdr := &tar.Header{Name: "k8scmdr-reaper", Mode: 0o755, Size: int64(len(bin)), Typeflag: tar.TypeReg, ModTime: time.Unix(0, 0)}
	if err := tw.WriteHeader(hdr); err != nil {
		return nil, "", err
	}
	if _, err := tw.Write(bin); err != nil {
		return nil, "", err
	}
	if err := tw.Close(); err != nil {
		return nil, "", err
	}
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(tb.Bytes())), nil
	}, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		return nil, "", err
	}
	// Zot takes OCI images only, not Docker's media types.
	base := mutate.ConfigMediaType(mutate.MediaType(empty.Image, types.OCIManifestSchema1), types.OCIConfigJSON)
	img, err := mutate.ConfigFile(base, &v1.ConfigFile{
		Architecture: "arm64",
		OS:           "linux",
		Config: v1.Config{
			Entrypoint: []string{"/k8scmdr-reaper"},
			User:       "65532:65532",
			Env:        []string{"TMPDIR=/tmp"},
		},
		RootFS: v1.RootFS{Type: "layers"},
	})
	if err != nil {
		return nil, "", err
	}
	img, err = mutate.AppendLayers(img, layer)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(bin)
	return img, hex.EncodeToString(sum[:])[:16], nil
}

type dialer interface {
	Dial(context.Context) (net.Conn, error)
}

// The host is a placeholder: every connection goes through the dialer.
const registryHost = "zot.k8scmdr.invalid"

func options(ctx context.Context, d dialer, auth authn.Authenticator) []remote.Option {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return d.Dial(ctx) }}
	return []remote.Option{remote.WithTransport(tr), remote.WithContext(ctx), remote.WithAuth(auth)}
}

// Push writes img to the cluster's registry as Repository:tag, dialing
// through d, and returns its digest.
func Push(ctx context.Context, d dialer, auth authn.Authenticator, img v1.Image, tag string) (v1.Hash, error) {
	ref, err := name.ParseReference(registryHost+"/"+Repository+":"+tag, name.Insecure)
	if err != nil {
		return v1.Hash{}, err
	}
	if err := remote.Write(ref, img, options(ctx, d, auth)...); err != nil {
		return v1.Hash{}, err
	}
	return img.Digest()
}

// Prune deletes every reaper image but keep's, so each upgrade does not
// leave the last one behind.
func Prune(ctx context.Context, d dialer, auth authn.Authenticator, keep string) error {
	repo, err := name.NewRepository(registryHost+"/"+Repository, name.Insecure)
	if err != nil {
		return err
	}
	opts := options(ctx, d, auth)
	tags, err := remote.List(repo, opts...)
	if err != nil {
		return err
	}
	kept, err := remote.Head(repo.Tag(keep), opts...)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range tags {
		if t == keep {
			continue
		}
		desc, err := remote.Head(repo.Tag(t), opts...)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if desc.Digest == kept.Digest {
			continue
		}
		if err := remote.Delete(repo.Digest(desc.Digest.String()), opts...); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t, err))
		}
	}
	return errors.Join(errs...)
}

// Install pushes the reaper to the cluster's registry and installs or
// upgrades its release, which runs it as one pod in platform.Namespace.
func Install(ctx context.Context, helm *platform.Installer, cfg *rest.Config, k kubernetes.Interface, c *v1alpha1.Cluster, log io.Writer) error {
	bin, err := Binary()
	if err != nil {
		return err
	}
	img, tag, err := Image(bin)
	if err != nil {
		return err
	}
	auth, err := platform.RegistryAuth(ctx, k)
	if err != nil {
		return err
	}
	fwd := kube.NewForwarder(cfg, k, platform.Namespace, "zot", 5000, nil)
	defer fwd.Reset()
	fmt.Fprintf(log, "reaper: pushing %s:%s to the cluster's registry\n", Repository, tag)
	digest, err := Push(ctx, fwd, auth, img, tag)
	if err != nil {
		return fmt.Errorf("pushing the reaper: %w", err)
	}
	values, err := chartValues(c, digest)
	if err != nil {
		return err
	}
	files, err := fs.Sub(chartFS, "chart")
	if err != nil {
		return err
	}
	err = helm.Apply(ctx, platform.Component{
		Release:   Release,
		Namespace: platform.Namespace,
		Files:     files,
		Values:    values,
	})
	if err != nil {
		return err
	}
	// The new reaper is running, so the old images can go. A failure here
	// costs only disk.
	if err := Prune(ctx, fwd, auth, tag); err != nil {
		fmt.Fprintf(log, "reaper: removing old images: %v\n", err)
	}
	return nil
}

// chartValues are the reaper chart's values for cluster c.
//
// The image is pinned by digest, not tag: unless spec.registry.pushAuth is
// set anyone in the cluster can push, and so replace a tag, and the reaper
// can delete nearly anything.
//
// The Cluster record holds only what the reaper reads (name, spec, hosted
// zone). Its hash restarts the pod, so status written on every `cluster up`
// (conditions, the API allowlist) must not change it.
func chartValues(c *v1alpha1.Cluster, digest v1.Hash) (map[string]any, error) {
	rec := v1alpha1.Cluster{
		TypeMeta:   c.TypeMeta,
		ObjectMeta: metav1.ObjectMeta{Name: c.Name},
		Spec:       c.Spec,
		Status:     v1alpha1.ClusterStatus{HostedZoneID: c.Status.HostedZoneID},
	}
	cluster, err := yaml.Marshal(&rec)
	if err != nil {
		return nil, err
	}
	v := map[string]any{
		"image":       fmt.Sprintf("registry.%s.%s/%s@%s", c.Name, c.Spec.DNS.Zone, Repository, digest),
		"configMap":   platform.ReaperConfigMap,
		"clusterYAML": string(cluster),
	}
	if len(c.Spec.Core) > 0 {
		v["core"] = map[string]any{"namespace": core.Namespace, "natsAccounts": core.NATSAccounts}
	}
	return v, nil
}
