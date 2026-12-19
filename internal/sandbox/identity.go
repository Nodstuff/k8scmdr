package sandbox

import (
	"context"
	"fmt"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"

	authv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/core"
)

// ShortName is the name k8scmdr knows a Kubernetes username by: for an AWS
// identity (arn:aws:sts::<account>:assumed-role/<role>/<session>) its
// session name, and in every case without any @domain.
func ShortName(username string) string {
	if strings.HasPrefix(username, "arn:") {
		username = username[strings.LastIndex(username, "/")+1:]
	}
	username, _, _ = strings.Cut(username, "@")
	return username
}

// DefaultName is the name a sandbox gets when none is given, in the CLI and
// the TUI alike: <user>-<project>. When that is too long for a sandbox name
// the user part is cut, not the Project's, so two Projects never share a
// default name; a Project name too long on its own is cut and ends in a hash
// of the whole name.
func DefaultName(user, proj string) string {
	u := strings.Trim(nonLabel.ReplaceAllString(strings.ToLower(user), "-"), "-")
	if u == "" {
		u = "me"
	}
	n := u + "-" + proj
	if len(n) > 20 {
		if keep := 20 - len(proj) - 1; keep >= 1 {
			n = strings.TrimRight(u[:min(keep, len(u))], "-") + "-" + proj
		} else {
			h := fnv.New32a()
			h.Write([]byte(n))
			n = strings.TrimRight(proj[:14], "-") + fmt.Sprintf("-%05x", h.Sum32()&0xfffff)
		}
	}
	if core.ValidateName(n) != nil {
		return proj
	}
	return n
}

var nonLabel = regexp.MustCompile(`[^a-z0-9-]+`)

// NameOf is the name k8scmdr knows a Kubernetes user by. EKS writes an SSO
// session name such as alice@example.com into the username as
// alice-example.com, so its raw session name, which EKS puts in the user's
// extra sessionName, is used when there is one. The cluster's ownership
// policy (platform chart, ownership.yaml) computes the same name in CEL, so
// the two must stay in step. Impersonation lowercases extra keys, hence
// both spellings.
func NameOf(u authv1.UserInfo) string {
	s, ok := u.Extra["sessionName"]
	if !ok {
		s = u.Extra["sessionname"]
	}
	if len(s) == 1 && s[0] != "" {
		return ShortName(s[0])
	}
	return ShortName(u.Username)
}

// user is who the cluster says is calling.
func user(ctx context.Context, e *Env) (authv1.UserInfo, error) {
	if e.user != nil {
		return *e.user, nil
	}
	r, err := e.Core.Kube.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		return authv1.UserInfo{}, fmt.Errorf("asking the cluster who you are: %w", err)
	}
	e.user = &r.Status.UserInfo
	return *e.user, nil
}

// system says whether the caller is Kubernetes itself or a service account,
// such as the reaper: the ownership rules are for people.
func system(ctx context.Context, e *Env) (bool, error) {
	u, err := user(ctx, e)
	return strings.HasPrefix(u.Username, "system:"), err
}

// Me is who the cluster says is calling, as NameOf.
func Me(ctx context.Context, e *Env) (string, error) {
	if e.me != "" {
		return e.me, nil
	}
	u, err := user(ctx, e)
	if err != nil {
		return "", err
	}
	me := NameOf(u)
	if me == "" || labelValue(me) != me {
		return "", fmt.Errorf("your name on the cluster, %q, is not usable as a sandbox owner", u.Username)
	}
	e.me = me
	return me, nil
}

// Admins are c's admins, its owner included.
func Admins(c *v1alpha1.Cluster) []string {
	out := slices.Clone(c.Spec.Admins)
	if c.Spec.Owner != "" && !slices.Contains(out, c.Spec.Owner) {
		out = append(out, c.Spec.Owner)
	}
	slices.Sort(out)
	return out
}

// IsAdmin says whether the caller may change every sandbox on e's cluster.
func IsAdmin(ctx context.Context, e *Env) (bool, error) {
	me, err := Me(ctx, e)
	if err != nil {
		return false, err
	}
	return slices.Contains(Admins(e.Core.Cluster), me), nil
}

// mayChange refuses the caller a sandbox owned by someone else, unless the
// caller is an admin. The cluster enforces the same rule; this says so
// before any work starts, and plainly.
func mayChange(ctx context.Context, e *Env, name, owner, verb string) error {
	if owner == "" {
		return nil
	}
	if sys, err := system(ctx, e); err != nil || sys {
		return err
	}
	me, err := Me(ctx, e)
	if err != nil {
		return err
	}
	if me == owner {
		return nil
	}
	admin, err := IsAdmin(ctx, e)
	if err != nil || admin {
		return err
	}
	return fmt.Errorf("sandbox %s belongs to %s: only they or an admin (%s) can %s it", name, owner, strings.Join(Admins(e.Core.Cluster), ", "), verb)
}

// Visible is what the caller sees of rows: everything for an admin (and
// for Kubernetes itself), else only their own sandboxes.
func Visible(ctx context.Context, e *Env, rows []Row) ([]Row, error) {
	if sys, err := system(ctx, e); err != nil || sys {
		return rows, err
	}
	admin, err := IsAdmin(ctx, e)
	if err != nil || admin {
		return rows, err
	}
	me, err := Me(ctx, e)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(r Row) bool { return r.Owner != me }), nil
}
