package sandbox

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestPruneRepoKeepsOnlyTheNewImage(t *testing.T) {
	var mu sync.Mutex
	var deleted []string
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			deleted = append(deleted, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
			mu.Unlock()
		}
		reg.ServeHTTP(w, r)
	}))
	defer srv.Close()
	repo, err := name.NewRepository(strings.TrimPrefix(srv.URL, "http://")+"/app/api", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	push := func(tags ...string) string {
		img, err := random.Image(64, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, tag := range tags {
			if err := remote.Write(repo.Tag(tag), img); err != nil {
				t.Fatal(err)
			}
		}
		d, _ := img.Digest()
		return d.String()
	}
	old1 := push("aaa")
	old2 := push("bbb-dirty-1")
	cur := push("ccc", "ccc-again") // the new image, under two tags

	if err := pruneRepo(repo, "ccc", nil); err != nil {
		t.Fatal(err)
	}
	slices.Sort(deleted)
	want := []string{old1, old2}
	slices.Sort(want)
	if !slices.Equal(deleted, want) {
		t.Errorf("deleted %v, want just the old images %v", deleted, want)
	}

	// This registry keeps a tag whose manifest is deleted, unlike Zot, so
	// every image is still tagged.
	deleted = nil
	if err := pruneRepo(repo, "", nil); err != nil {
		t.Fatal(err)
	}
	slices.Sort(deleted)
	want = []string{old1, old2, cur}
	slices.Sort(want)
	if !slices.Equal(deleted, want) {
		t.Errorf("with nothing to keep, deleted %v; want every image once, %v", deleted, want)
	}
}
