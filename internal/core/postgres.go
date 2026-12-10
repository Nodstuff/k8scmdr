package core

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Nodstuff/k8scmdr/api/v1alpha1"
	"github.com/Nodstuff/k8scmdr/internal/platform"
)

//go:embed charts/postgres charts/postgres/templates/*.yaml
var postgresChart embed.FS

const postgresRelease = "core-postgres"

// postgres is one Postgres (pgvector image) StatefulSet; a tenant is a
// database owned by a role of the same name, which only that role and the
// admin may connect to.
type postgres struct{}

func (postgres) Components(_ *Env, spec v1alpha1.ClusterCore) []platform.Component {
	files, err := fs.Sub(postgresChart, "charts/postgres")
	if err != nil {
		panic(err)
	}
	vals := map[string]any{}
	if spec.Storage != nil {
		vals["storage"] = spec.Storage.String()
	}
	return []platform.Component{{Release: postgresRelease, Namespace: Namespace, Files: files, Values: vals}}
}

func (postgres) Prepare(context.Context, *Env) error { return nil }
func (postgres) Ready(context.Context, *Env) error   { return nil }

// admin connects as the superuser through a port-forward.
func (postgres) admin(ctx context.Context, e *Env, db string) (*pgx.Conn, error) {
	pw, err := e.secret(ctx, postgresRelease, "password")
	if err != nil {
		return nil, err
	}
	cfg, err := pgx.ParseConfig(fmt.Sprintf("postgres://postgres:%s@core-postgres/%s?sslmode=disable", url.QueryEscape(pw), db))
	if err != nil {
		return nil, err
	}
	fwd := e.Forward(postgresRelease, 5432)
	cfg.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) { return fwd.Dial(ctx) }
	cfg.LookupFunc = func(context.Context, string) ([]string, error) { return []string{"forwarded"}, nil }
	return pgx.ConnectConfig(ctx, cfg)
}

func (p postgres) CreateTenant(ctx context.Context, e *Env, t Tenant, prev map[string]string) (map[string]string, error) {
	name := ident("t_", t.Name)
	pw := keep(prev, "password")
	conn, err := p.admin(ctx, e, "postgres")
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)

	role := pgx.Identifier{name}.Sanitize()
	var exists bool
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", name).Scan(&exists); err != nil {
		return nil, err
	}
	verb := "CREATE"
	if exists {
		verb = "ALTER"
	}
	// Passwords cannot be bind parameters in DDL.
	if _, err := conn.Exec(ctx, fmt.Sprintf("%s ROLE %s LOGIN PASSWORD %s", verb, role, quote(pw))); err != nil {
		return nil, err
	}
	if err := conn.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		if _, err := conn.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s OWNER %s", role, role)); err != nil {
			return nil, err
		}
	}
	// Tenants share a server, not data: no one else may connect.
	if _, err := conn.Exec(ctx, fmt.Sprintf("REVOKE ALL ON DATABASE %s FROM PUBLIC", role)); err != nil {
		return nil, err
	}

	if len(t.Extensions) > 0 {
		db, err := p.admin(ctx, e, name)
		if err != nil {
			return nil, err
		}
		defer db.Close(ctx)
		for _, ext := range t.Extensions {
			if _, err := db.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS "+pgx.Identifier{ext}.Sanitize()); err != nil {
				return nil, fmt.Errorf("extension %s: %w", ext, err)
			}
		}
	}

	host := fmt.Sprintf("%s.%s.svc.cluster.local", postgresRelease, Namespace)
	return map[string]string{
		"host":     host,
		"port":     "5432",
		"database": name,
		"user":     name,
		"password": pw,
		"url":      fmt.Sprintf("postgres://%s:%s@%s:5432/%s?sslmode=disable", name, url.QueryEscape(pw), host, name),
	}, nil
}

func (p postgres) DeleteTenant(ctx context.Context, e *Env, t Tenant) error {
	name := pgx.Identifier{ident("t_", t.Name)}.Sanitize()
	conn, err := p.admin(ctx, e, "postgres")
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "DROP ROLE IF EXISTS "+name)
	return err
}

// quote is a SQL string literal.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// Keys implements Provider.
func (postgres) Keys() []string {
	return []string{"host", "port", "database", "user", "password", "url"}
}
