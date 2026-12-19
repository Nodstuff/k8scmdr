package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

const (
	natsRelease = "core-nats"
	// NATSAccounts, in Namespace, holds the account list. k8scmdr owns it,
	// not Helm, so an upgrade never drops tenants; the chart's reloader
	// watches it.
	NATSAccounts = "core-nats-accounts"
	adminAccount = "K8SCMDR"
)

// natsProvider runs one NATS server with JetStream. A tenant is an account
// with its own subjects, streams and JetStream quota; its user's
// credentials in the URL select it.
type natsProvider struct{}

func (natsProvider) Components(_ *Env, spec v1alpha1.ClusterCore) []platform.Component {
	size := "10Gi"
	if spec.Storage != nil {
		size = spec.Storage.String()
	}
	mount := map[string]any{"name": "accounts", "mountPath": "/etc/nats-accounts"}
	addMount := []any{map[string]any{"op": "add", "path": "/volumeMounts/-", "value": mount}}
	return []platform.Component{{
		Release:   natsRelease,
		Namespace: Namespace,
		Chart:     "nats",
		RepoURL:   "https://nats-io.github.io/k8s/helm/charts/",
		Version:   "2.15.3",
		Values: map[string]any{
			"config": map[string]any{
				"jetstream": map[string]any{
					"enabled":   true,
					"fileStore": map[string]any{"pvc": map[string]any{"size": size}},
					// Tenant accounts get a memory quota, and NATS refuses
					// one when the server has no memory store. A ceiling
					// on what tenants may reserve, not memory allocated:
					// room for several tenants at a few hundred MB each.
					"memoryStore": map[string]any{"enabled": true, "maxSize": "4Gi"},
				},
				// The chart's reloader also watches included files.
				"merge": map[string]any{"zz$include": "../nats-accounts/accounts.conf"},
			},
			"podTemplate": map[string]any{"patch": []any{map[string]any{
				"op": "add", "path": "/spec/volumes/-",
				"value": map[string]any{"name": "accounts", "secret": map[string]any{"secretName": NATSAccounts}},
			}}},
			// The chart copies the server's /etc/ mounts into the reloader.
			"container": map[string]any{"patch": addMount},
			"natsBox":   map[string]any{"enabled": false},
		},
	}}
}

// account is one entry of the account list.
type account struct {
	User     string `json:"user"`
	Password string `json:"password"`
	// MaxFile and MaxMem cap the account's JetStream use, such as "1G".
	MaxFile string `json:"maxFile,omitempty"`
	MaxMem  string `json:"maxMem,omitempty"`
}

func (natsProvider) Prepare(ctx context.Context, e *Env) error {
	_, err := e.Kube.CoreV1().Secrets(Namespace).Get(ctx, NATSAccounts, metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		return err
	}
	accts := map[string]account{adminAccount: {User: "k8scmdr", Password: password()}}
	s, err := accountsSecret(accts)
	if err != nil {
		return err
	}
	_, err = e.Kube.CoreV1().Secrets(Namespace).Create(ctx, s, metav1.CreateOptions{})
	return err
}

func (natsProvider) Ready(context.Context, *Env) error { return nil }

func accountsSecret(accts map[string]account) (*corev1.Secret, error) {
	js, err := json.MarshalIndent(accts, "", "  ")
	if err != nil {
		return nil, err
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: NATSAccounts, Namespace: Namespace},
		Data: map[string][]byte{
			"accounts.json": js,
			"accounts.conf": []byte(accountsConf(accts)),
		},
	}, nil
}

// accountsConf renders the account list as NATS config.
func accountsConf(accts map[string]account) string {
	names := make([]string, 0, len(accts))
	for n := range accts {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString("# Written by k8scmdr from accounts.json; do not edit.\naccounts: {\n")
	for _, n := range names {
		a := accts[n]
		js := "enabled"
		if a.MaxFile != "" || a.MaxMem != "" {
			js = fmt.Sprintf("{ max_file: %s, max_mem: %s }", orDefault(a.MaxFile, "-1"), orDefault(a.MaxMem, "-1"))
		}
		fmt.Fprintf(&b, "  %s: {\n    jetstream: %s\n    users: [ { user: %q, password: %q } ]\n  }\n", n, js, a.User, a.Password)
	}
	b.WriteString("}\n")
	return b.String()
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// updateAccounts applies change to the account list, retrying on conflict.
func updateAccounts(ctx context.Context, e *Env, change func(map[string]account)) error {
	secrets := e.Kube.CoreV1().Secrets(Namespace)
	return wait.ExponentialBackoffWithContext(ctx, wait.Backoff{Steps: 5, Duration: 200 * time.Millisecond, Factor: 2}, func(ctx context.Context) (bool, error) {
		cur, err := secrets.Get(ctx, NATSAccounts, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		accts := map[string]account{}
		if err := json.Unmarshal(cur.Data["accounts.json"], &accts); err != nil {
			return false, fmt.Errorf("%s: %w", NATSAccounts, err)
		}
		change(accts)
		next, err := accountsSecret(accts)
		if err != nil {
			return false, err
		}
		cur.Data = next.Data
		_, err = secrets.Update(ctx, cur, metav1.UpdateOptions{})
		if apierrors.IsConflict(err) {
			return false, nil
		}
		return err == nil, err
	})
}

func (p natsProvider) CreateTenant(ctx context.Context, e *Env, t Tenant, prev map[string]string) (map[string]string, error) {
	acct := strings.ToUpper(ident("T_", t.Name))
	user := ident("t_", t.Name)
	pw := keep(prev, "password")
	if err := updateAccounts(ctx, e, func(m map[string]account) {
		m[acct] = account{User: user, Password: pw, MaxFile: orDefault(t.JetStreamMaxFile, "1G"), MaxMem: orDefault(t.JetStreamMaxMem, "64M")}
	}); err != nil {
		return nil, err
	}

	// The kubelet refreshes a mounted Secret on its sync period (a minute or
	// more) unless the pod changes; then the reloader reloads NATS. Wait
	// until the account works.
	nudgePods(ctx, e)
	fmt.Fprintf(e.Log, "core nats: waiting for account %s to load\n", acct)
	var last error
	err := wait.PollUntilContextTimeout(ctx, 3*time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		nc, err := p.connect(e, user, pw)
		if err != nil {
			last = err
			return false, nil
		}
		defer nc.Close()
		js, err := jetstream.New(nc)
		if err != nil {
			last = err
			return false, nil
		}
		if _, err := js.AccountInfo(ctx); err != nil {
			last = err
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return nil, fmt.Errorf("account %s never became usable: %v", acct, last)
	}
	host := fmt.Sprintf("%s.%s.svc.cluster.local", natsRelease, Namespace)
	return map[string]string{
		"account":  acct,
		"user":     user,
		"password": pw,
		"url":      fmt.Sprintf("nats://%s:%s@%s:4222", user, pw, host),
	}, nil
}

func (p natsProvider) DeleteTenant(ctx context.Context, e *Env, t Tenant) error {
	acct := strings.ToUpper(ident("T_", t.Name))
	cur, err := e.Kube.CoreV1().Secrets(Namespace).Get(ctx, NATSAccounts, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	accts := map[string]account{}
	if err := json.Unmarshal(cur.Data["accounts.json"], &accts); err != nil {
		return err
	}
	a, ok := accts[acct]
	if !ok {
		return nil
	}
	// Streams (and KV buckets, which are streams) outlive the account on
	// disk, so delete them first, as the tenant.
	if nc, err := p.connect(e, a.User, a.Password); err == nil {
		defer nc.Close()
		if js, err := jetstream.New(nc); err == nil {
			names := js.StreamNames(ctx)
			for n := range names.Name() {
				if err := js.DeleteStream(ctx, n); err != nil {
					return fmt.Errorf("stream %s: %w", n, err)
				}
			}
			if err := names.Err(); err != nil && err != jetstream.ErrEndOfData {
				return err
			}
		}
	} else {
		fmt.Fprintf(e.Log, "core nats: cannot connect as %s (%v); removing the account without emptying it\n", acct, err)
	}
	if err := updateAccounts(ctx, e, func(m map[string]account) { delete(m, acct) }); err != nil {
		return err
	}
	nudgePods(ctx, e)
	return nil
}

// nudgePods annotates the NATS pods, which makes the kubelet refresh their
// Secret volumes now rather than on its next periodic sync. Best effort.
func nudgePods(ctx context.Context, e *Env) {
	pods, err := e.Kube.CoreV1().Pods(Namespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + natsRelease})
	if err != nil {
		return
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{"k8scmdr.dev/accounts-changed":%q}}}`, time.Now().UTC().Format(time.RFC3339Nano))
	for _, p := range pods.Items {
		_, _ = e.Kube.CoreV1().Pods(Namespace).Patch(ctx, p.Name, types.MergePatchType, patch, metav1.PatchOptions{})
	}
}

// connect reaches the server through a port-forward.
func (natsProvider) connect(e *Env, user, pw string) (*nats.Conn, error) {
	fwd := e.Forward(natsRelease, 4222)
	return nats.Connect("nats://"+natsRelease+":4222",
		nats.UserInfo(user, pw),
		nats.SetCustomDialer(dialer{fwd}),
		nats.NoReconnect(),
		nats.Timeout(10*time.Second),
	)
}

type dialer struct{ f Dialer }

func (d dialer) Dial(_, _ string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return d.f.Dial(ctx)
}

// Keys implements Provider.
func (natsProvider) Keys() []string { return []string{"account", "user", "password", "url"} }
