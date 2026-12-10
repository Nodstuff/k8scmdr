package core

import (
	"context"
	"fmt"
	"net"
	"time"

	dexapi "github.com/dexidp/dex/api/v2"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

const (
	dexRelease = "core-dex"
	// dexAdmin holds the login of the one local user Dex starts with.
	dexAdmin = "core-dex-admin"
)

// dex is one Dex, served at http://dex.<cluster>.<zone> through the
// sandboxes Gateway, with its local password database on. A tenant is an
// OIDC client registered through Dex's gRPC API.
type dex struct{}

// issuer is https once the cluster has its wildcard certificate (a hosted
// zone means cert-manager issues one), since browsers and OIDC libraries
// both want it; plain http before that.
func (dex) issuer(e *Env) string {
	if e.Cluster.Status.HostedZoneID != "" {
		return "https://dex." + e.Domain()
	}
	return "http://dex." + e.Domain()
}

func (d dex) Components(e *Env, _ v1alpha1.ClusterCore) []platform.Component {
	return []platform.Component{{
		Release:   dexRelease,
		Namespace: Namespace,
		Chart:     "dex",
		RepoURL:   "https://charts.dexidp.io",
		Version:   "0.26.0",
		Values: map[string]any{
			"grpc": map[string]any{"enabled": true},
			"config": map[string]any{
				"issuer":           d.issuer(e),
				"storage":          map[string]any{"type": "kubernetes", "config": map[string]any{"inCluster": true}},
				"enablePasswordDB": true,
				// passwordConnector allows the password grant, so scripts
				// and tests can get a token without a browser.
				"oauth2": map[string]any{"skipApprovalScreen": true, "passwordConnector": "local"},
			},
			"httpRoute": map[string]any{
				"enabled": true,
				// Every listener: http, and https once the certificate exists.
				"parentRefs": []any{map[string]any{"name": platform.Gateway, "namespace": platform.Namespace}},
				"hostnames":  []any{"dex." + e.Domain()},
			},
		},
	}}
}

func (dex) Prepare(context.Context, *Env) error { return nil }

// Ready creates the admin user once and keeps its login in core-dex-admin.
func (d dex) Ready(ctx context.Context, e *Env) error {
	email := "admin@" + e.Domain()
	secrets := e.Kube.CoreV1().Secrets(Namespace)
	cur, err := secrets.Get(ctx, dexAdmin, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	oldEmail, pw := "", password()
	if err == nil {
		if string(cur.Data["email"]) == email {
			return nil
		}
		// The cluster's domain changed: move the admin to the new address,
		// keeping its password.
		oldEmail = string(cur.Data["email"])
		if p := string(cur.Data["password"]); p != "" {
			pw = p
		}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := d.call(ctx, e, func(c dexapi.DexClient) error {
		r, err := c.CreatePassword(ctx, &dexapi.CreatePasswordReq{Password: &dexapi.Password{
			Email: email, Hash: hash, Username: "admin", UserId: "k8scmdr-admin",
		}})
		if err != nil {
			return err
		}
		if r.AlreadyExists {
			if _, err := c.UpdatePassword(ctx, &dexapi.UpdatePasswordReq{Email: email, NewHash: hash, NewUsername: "admin"}); err != nil {
				return err
			}
		}
		if oldEmail != "" && oldEmail != email {
			_, err = c.DeletePassword(ctx, &dexapi.DeletePasswordReq{Email: oldEmail})
		}
		return err
	}); err != nil {
		return err
	}
	data := map[string][]byte{"email": []byte(email), "password": []byte(pw)}
	if cur != nil && cur.Name != "" {
		cur.Data = data
		_, err = secrets.Update(ctx, cur, metav1.UpdateOptions{})
		return err
	}
	_, err = secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: dexAdmin, Namespace: Namespace},
		Data:       data,
	}, metav1.CreateOptions{})
	return err
}

func (d dex) CreateTenant(ctx context.Context, e *Env, t Tenant, prev map[string]string) (map[string]string, error) {
	// A public client has no secret: Dex compares the secret on every
	// token request, so the browser's empty one must match.
	secret := ""
	if !t.Public {
		secret = keep(prev, "clientSecret")
	}
	redirects := t.RedirectURIs
	if len(redirects) == 0 {
		redirects = []string{fmt.Sprintf("http://%s.%s/callback", t.Name, e.Domain())}
	}
	err := d.call(ctx, e, func(c dexapi.DexClient) error {
		got, err := c.GetClient(ctx, &dexapi.GetClientReq{Id: t.Name})
		// Dex cannot change a client's secret or public flag in place.
		if err == nil && got.Client != nil && got.Client.Secret == secret && got.Client.Public == t.Public {
			_, err = c.UpdateClient(ctx, &dexapi.UpdateClientReq{Id: t.Name, Name: t.Name, RedirectUris: redirects})
			return err
		}
		// Missing, or its secret was lost: start again.
		if _, err := c.DeleteClient(ctx, &dexapi.DeleteClientReq{Id: t.Name}); err != nil {
			return err
		}
		_, err = c.CreateClient(ctx, &dexapi.CreateClientReq{Client: &dexapi.Client{
			Id: t.Name, Name: t.Name, Secret: secret, RedirectUris: redirects, Public: t.Public,
		}})
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]string{
		"issuer":       d.issuer(e),
		"clientID":     t.Name,
		"clientSecret": secret,
	}, nil
}

func (d dex) DeleteTenant(ctx context.Context, e *Env, t Tenant) error {
	return d.call(ctx, e, func(c dexapi.DexClient) error {
		_, err := c.DeleteClient(ctx, &dexapi.DeleteClientReq{Id: t.Name})
		return err
	})
}

// call runs fn against Dex's gRPC API through a port-forward, retrying
// while Dex starts.
func (dex) call(ctx context.Context, e *Env, fn func(dexapi.DexClient) error) error {
	fwd := e.Forward(dexRelease, 5557)
	conn, err := grpc.NewClient("passthrough:///dex",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return fwd.Dial(ctx) }),
	)
	if err != nil {
		return err
	}
	defer conn.Close()
	c := dexapi.NewDexClient(conn)
	var last error
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		if _, err := c.GetVersion(ctx, &dexapi.VersionReq{}); err != nil {
			last = err
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("dex gRPC API: %v", last)
	}
	return fn(c)
}

// Keys implements Provider.
func (dex) Keys() []string { return []string{"issuer", "clientID", "clientSecret"} }

// DexAdmin returns the login of the cluster Dex's admin user, which every
// sandbox using Dex can log in with.
func DexAdmin(ctx context.Context, e *Env) (email, password string, err error) {
	s, err := e.Kube.CoreV1().Secrets(Namespace).Get(ctx, dexAdmin, metav1.GetOptions{})
	if err != nil {
		return "", "", err
	}
	return string(s.Data["email"]), string(s.Data["password"]), nil
}
