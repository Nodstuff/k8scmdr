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
	return pruneImages(ctx, e, images, nil)
}

// pruneImages deletes every tag in the repositories of images, and of keep,
// except the tags in keep: after a deploy, the images earlier deploys
// pushed that the new one no longer runs.
func pruneImages(ctx context.Context, e *Env, images, keep map[string]build.Image) error {
	d := e.Core.DialService(platform.Namespace, "zot", 5000)
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return d.Dial(ctx) }}
	auth, err := platform.RegistryAuth(ctx, e.Core.Kube)
	if err != nil {
		return err
	}
	opts := []remote.Option{remote.WithTransport(tr), remote.WithContext(ctx), remote.WithAuth(auth)}
	kept := map[string]string{} // repository path → tag
	for _, img := range keep {
		if _, path, ok := strings.Cut(img.Repository, "/"); ok {
			kept[path] = img.Tag
		}
	}
	all := map[string]build.Image{}
	for _, m := range []map[string]build.Image{images, keep} {
		for _, img := range m {
			all[img.Repository] = img
		}
	}
	var errs []error
	for _, path := range repoPaths(all) {
		repo, err := name.NewRepository(registryHost+"/"+path, name.Insecure)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := pruneRepo(repo, kept[path], opts); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

// pruneRepo deletes every manifest a tag of repo points at, except the one
// keepTag points at (none when keepTag is empty).
func pruneRepo(repo name.Repository, keepTag string, opts []remote.Option) error {
	tags, err := remote.List(repo, opts...)
	if isNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	// Tags can share a manifest; delete each digest once, and never the
	// kept tag's.
	done := map[string]bool{}
	if keepTag != "" {
		desc, err := remote.Head(repo.Tag(keepTag), opts...)
		if err != nil {
			return fmt.Errorf("finding the image to keep, %s: %w", keepTag, err)
		}
		done[desc.Digest.String()] = true
	}
	var errs []error
	for _, tag := range tags {
		desc, err := remote.Head(repo.Tag(tag), opts...)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", tag, err))
			continue
		}
		dg := desc.Digest.String()
		if done[dg] {
			continue
		}
		done[dg] = true
		if err := remote.Delete(repo.Digest(dg), opts...); err != nil && !isNotFound(err) {
			errs = append(errs, fmt.Errorf("@%s: %w", dg, err))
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
