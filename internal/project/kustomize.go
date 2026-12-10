package project

import (
	"bytes"
	"fmt"
	"strings"

	"helm.sh/helm/v4/pkg/postrenderer"
	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/kustomize/kyaml/kio"
	kyaml "sigs.k8s.io/kustomize/kyaml/yaml"
)

// ImageRewrite points the images in rendered workloads at one built image.
type ImageRewrite struct {
	// Name is the image's name in the Project.
	Name string
	// Match is the repository to replace. Empty matches Name, or anything
	// ending in /Name.
	Match string
	// Ref is the pushed image, repository:tag.
	Ref string
}

func (r ImageRewrite) matches(repo string) bool {
	if r.Match != "" {
		return repo == r.Match
	}
	return repo == r.Name || strings.HasSuffix(repo, "/"+r.Name)
}

// kustomizer is the post-renderer behind a kustomize Project. The release's
// chart has no templates, so Helm hands it an empty stream: it ignores that,
// builds the kustomization, and returns the result with built images swapped
// in.
type kustomizer struct {
	dir    string
	images []ImageRewrite
}

// Run builds the kustomization. It reads files from disk, so it must run
// while the checkout is still there.
func (k *kustomizer) Run(_ *bytes.Buffer) (*bytes.Buffer, error) {
	m, err := krusty.MakeKustomizer(krusty.MakeDefaultOptions()).Run(filesys.MakeFsOnDisk(), k.dir)
	if err != nil {
		return nil, fmt.Errorf("kustomize build %s: %w", k.dir, err)
	}
	b, err := m.AsYaml()
	if err != nil {
		return nil, fmt.Errorf("kustomize build %s: %w", k.dir, err)
	}
	out, err := rewriteImages(string(b), k.images)
	if err != nil {
		return nil, err
	}
	return bytes.NewBufferString(out), nil
}

// podSpecPaths says where each workload kind keeps its pod spec.
var podSpecPaths = map[string][]string{
	"Deployment":  {"spec", "template", "spec"},
	"StatefulSet": {"spec", "template", "spec"},
	"DaemonSet":   {"spec", "template", "spec"},
	"Job":         {"spec", "template", "spec"},
	"CronJob":     {"spec", "jobTemplate", "spec", "template", "spec"},
	"Pod":         {"spec"},
}

// rewriteImages sets the image of every container and init container, in
// the kinds of podSpecPaths, that an ImageRewrite matches: the same as a
// kustomize images: override, but with the reference k8scmdr pushed.
func rewriteImages(manifest string, images []ImageRewrite) (string, error) {
	if len(images) == 0 {
		return manifest, nil
	}
	nodes, err := kio.ParseAll(manifest)
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		path, ok := podSpecPaths[n.GetKind()]
		if !ok {
			continue
		}
		spec, err := n.Pipe(kyaml.Lookup(path...))
		if err != nil {
			return "", err
		}
		if spec == nil {
			continue
		}
		for _, list := range []string{"containers", "initContainers"} {
			l, err := spec.Pipe(kyaml.Lookup(list))
			if err != nil {
				return "", err
			}
			if l == nil {
				continue
			}
			els, err := l.Elements()
			if err != nil {
				return "", fmt.Errorf("%s %s: %s: %w", n.GetKind(), n.GetName(), list, err)
			}
			for _, c := range els {
				img, err := c.Pipe(kyaml.Lookup("image"))
				if err != nil {
					return "", err
				}
				cur := kyaml.GetValue(img)
				if cur == "" {
					continue
				}
				repo := imageRepository(cur)
				for _, r := range images {
					if r.matches(repo) {
						if err := c.PipeE(kyaml.SetField("image", kyaml.NewStringRNode(r.Ref))); err != nil {
							return "", err
						}
						break
					}
				}
			}
		}
	}
	return kio.StringAll(nodes)
}

// imageRepository is an image reference without its tag or digest.
func imageRepository(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	// A colon after the last slash is a tag; before it, a registry port.
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

// chain runs post-renderers in order, each on the last one's output.
type chain []postrenderer.PostRenderer

func (c chain) Run(in *bytes.Buffer) (*bytes.Buffer, error) {
	for _, r := range c {
		out, err := r.Run(in)
		if err != nil {
			return nil, err
		}
		in = out
	}
	return in, nil
}
