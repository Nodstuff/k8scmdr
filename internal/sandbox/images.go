package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/Nodstuff/k8scmdr/internal/build"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

// registryHost is a placeholder: every request is dialled through the Zot
// Service, however the name reads.
const registryHost = "zot.k8scmdr.invalid"

// deleteImages deletes every tag of each repository the sandbox pushed, so
// Zot's garbage collection can free the layers. The repositories come from
// the sandbox's own record, never from a name prefix, so another sandbox's
// images (or k8scmdr's) cannot match.
func deleteImages(ctx context.Context, e *Env, images map[string]build.Image) error {
	d := e.Core.DialService(platform.Namespace, "zot", 5000)
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return d.Dial(ctx) }}
	auth, err := platform.RegistryAuth(ctx, e.Core.Kube)
	if err != nil {
		return err
	}
	opts := []remote.Option{remote.WithTransport(tr), remote.WithContext(ctx), remote.WithAuth(auth)}
	var errs []error
	for _, path := range repoPaths(images) {
		repo, err := name.NewRepository(registryHost+"/"+path, name.Insecure)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		tags, err := remote.List(repo, opts...)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		// Tags can share a manifest; delete each digest once.
		done := map[string]bool{}
		for _, tag := range tags {
			desc, err := remote.Head(repo.Tag(tag), opts...)
			if isNotFound(err) {
				continue
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s:%s: %w", path, tag, err))
				continue
			}
			dg := desc.Digest.String()
			if done[dg] {
				continue
			}
			done[dg] = true
			if err := remote.Delete(repo.Digest(dg), opts...); err != nil && !isNotFound(err) {
				errs = append(errs, fmt.Errorf("%s@%s: %w", path, dg, err))
			}
		}
	}
	return errors.Join(errs...)
}

// repoPaths returns each image's repository without its registry host, once
// each, sorted.
func repoPaths(images map[string]build.Image) []string {
	seen := map[string]bool{}
	var out []string
	for _, img := range images {
		_, path, ok := strings.Cut(img.Repository, "/")
		if !ok || path == "" || seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

func isNotFound(err error) bool {
	var te *transport.Error
	return errors.As(err, &te) && te.StatusCode == http.StatusNotFound
}
