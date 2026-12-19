// Package build builds a sandbox's images on this machine and pushes them
// to the cluster's registry: ko for Go commands, docker or Apple's container
// for Dockerfiles, always for linux/arm64 (the nodes are Graviton).
package build

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
)

// Platform is what every image is built for.
const Platform = "linux/arm64"

// Image is a pushed image.
type Image struct {
	Repository string
	Tag        string
	// Digest is the manifest digest, when the builder reports it.
	Digest string
}

// Ref is repository:tag.
func (i Image) Ref() string { return i.Repository + ":" + i.Tag }

// Builder builds and pushes.
type Builder struct {
	// Source is the checkout the images build from.
	Source string
	// Repo is where images go: <registry>/<sandbox>; each image is Repo/<name>.
	Repo string
	Log  io.Writer
	// Tool overrides the Dockerfile builder: docker or container.
	Tool string
}

// Tag names a build of the source: the commit, plus a time when the tree
// has uncommitted changes, so a dirty rebuild never reuses a cached tag.
func Tag(ctx context.Context, dir string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--short=12", "HEAD").Output()
	if err != nil {
		return "local-" + strconv.FormatInt(time.Now().Unix(), 36)
	}
	tag := strings.TrimSpace(string(out))
	st, err := exec.CommandContext(ctx, "git", "-C", dir, "status", "--porcelain", "--untracked-files=no").Output()
	if err != nil || len(bytes.TrimSpace(st)) > 0 {
		tag += "-dirty-" + strconv.FormatInt(time.Now().Unix(), 36)
	}
	return tag
}

// Prepare runs img's prepare command in the checkout. Prepare commands may
// share files in the checkout, so run them one at a time, before any Build.
func (b *Builder) Prepare(ctx context.Context, img v1alpha1.ImageBuild) error {
	if len(img.Prepare) == 0 {
		return nil
	}
	if err := b.run(ctx, img.Name, b.Source, nil, img.Prepare...); err != nil {
		return fmt.Errorf("image %s: prepare: %w", img.Name, err)
	}
	return nil
}

// Build builds one image, once it is prepared, and pushes it with tag.
// Builds of different images may run at once.
func (b *Builder) Build(ctx context.Context, img v1alpha1.ImageBuild, tag string) (Image, error) {
	out := Image{Repository: b.Repo + "/" + img.Name, Tag: tag}
	switch {
	case img.Ko != nil:
		ref, err := b.ko(ctx, img, out)
		if err != nil {
			return out, fmt.Errorf("image %s: %w", img.Name, err)
		}
		if _, d, ok := strings.Cut(ref, "@"); ok {
			out.Digest = d
		}
	case img.Context != "":
		if err := b.dockerfile(ctx, img, out); err != nil {
			return out, fmt.Errorf("image %s: %w", img.Name, err)
		}
	default:
		return out, fmt.Errorf("image %s: set ko or context", img.Name)
	}
	return out, nil
}

func (b *Builder) ko(ctx context.Context, img v1alpha1.ImageBuild, out Image) (string, error) {
	if _, err := exec.LookPath("ko"); err != nil {
		return "", fmt.Errorf("ko is not installed (https://ko.build/install/)")
	}
	var stdout bytes.Buffer
	env := []string{"KO_DOCKER_REPO=" + out.Repository}
	c := b.cmd(ctx, img.Name, b.Source, env, "ko", "build", "--bare", "--platform="+Platform,
		"--tags="+out.Tag, "--sbom=none", img.Ko.ImportPath)
	c.Stdout = io.MultiWriter(&stdout, c.Stdout)
	if err := c.Run(); err != nil {
		return "", err
	}
	lines := strings.Fields(stdout.String())
	if len(lines) == 0 {
		return "", fmt.Errorf("ko printed no image")
	}
	return lines[len(lines)-1], nil
}

func (b *Builder) dockerfile(ctx context.Context, img v1alpha1.ImageBuild, out Image) error {
	dir := filepath.Join(b.Source, img.Context)
	// Relative to the context, as the API documents (default Dockerfile).
	df := img.Dockerfile
	if df == "" {
		df = "Dockerfile"
	}
	if !filepath.IsAbs(df) {
		df = filepath.Join(dir, df)
	}
	tool := b.Tool
	if tool == "" {
		tool = DockerfileTool(ctx)
	}
	switch tool {
	case "docker":
		return b.run(ctx, img.Name, dir, nil, "docker", "buildx", "build", "--platform", Platform,
			"-f", df, "-t", out.Ref(), "--push", ".")
	case "container":
		if err := b.run(ctx, img.Name, dir, nil, "container", "build", "--platform", Platform,
			"--progress", "plain", "-f", df, "-t", out.Ref(), "."); err != nil {
			return err
		}
		return b.run(ctx, img.Name, dir, nil, "container", "image", "push", "--platform", Platform,
			"--progress", "none", out.Ref())
	case "":
		return fmt.Errorf("no Dockerfile builder: start Docker, or install Apple's container (https://github.com/apple/container) and run `container system start`")
	default:
		return fmt.Errorf("unknown builder %q: docker or container", tool)
	}
}

// DockerfileTool picks a working Dockerfile builder: docker if its daemon
// answers, else Apple's container if its services run, else "".
func DockerfileTool(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := exec.LookPath("docker"); err == nil {
		if exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").Run() == nil {
			return "docker"
		}
	}
	if _, err := exec.LookPath("container"); err == nil {
		if exec.CommandContext(ctx, "container", "system", "status").Run() == nil {
			return "container"
		}
	}
	return ""
}

func (b *Builder) run(ctx context.Context, name, dir string, env []string, argv ...string) error {
	return b.cmd(ctx, name, dir, env, argv...).Run()
}

// cmd runs argv in dir with its output prefixed by the image name.
func (b *Builder) cmd(ctx context.Context, name, dir string, env []string, argv ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), env...)
	w := prefixWriter(b.Log, "  "+name+" │ ")
	c.Stdout, c.Stderr = w, w
	return c
}

func prefixWriter(w io.Writer, prefix string) io.Writer {
	if w == nil {
		return io.Discard
	}
	return &prefixed{w: w, prefix: prefix}
}

// prefixed writes each complete line with a prefix; carriage returns
// (progress bars) end a line too.
type prefixed struct {
	mu     sync.Mutex
	w      io.Writer
	prefix string
	buf    []byte
}

func (p *prefixed) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.buf = append(p.buf, b...)
	for {
		i := bytes.IndexAny(p.buf, "\r\n")
		if i < 0 {
			break
		}
		if line := bytes.TrimSpace(p.buf[:i]); len(line) > 0 {
			fmt.Fprintf(p.w, "%s%s\n", p.prefix, line)
		}
		p.buf = p.buf[i+1:]
	}
	return len(b), nil
}
