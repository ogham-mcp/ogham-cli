//go:build pgcontainer

// Native SQL under ogham-mcp's opt-in Postgres tenant isolation (TBU-312).
//
// The template (testdata/schema_postgres_rls.sql, vendored by `make
// sync-schema`) re-keys profile_settings to (tenant_id, profile) and keeps
// the constraint name profile_settings_pkey. An upsert that lists columns --
// ON CONFLICT (profile) -- then matches no constraint and fails for every
// tenant. This runs the native TTL write as two tenant roles against a real
// template install.
//
// It uses its OWN container: the template forces row-level security on the
// table owner, which would break every test sharing testDSN's container.

package native

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	rlsTenantA = "11111111-1111-1111-1111-111111111111"
	rlsTenantB = "22222222-2222-2222-2222-222222222222"
)

// rlsDSNs boots a pgvector container with the base schema, applies the
// tenant-isolation template with psql inside the container, and adds two
// tenant roles. Returns the admin DSN and one DSN per tenant role.
func rlsDSNs(t *testing.T) (admin, tenantA, tenantB string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	schema := filepath.Join(wd, "testdata", "schema_postgres.sql")
	template := filepath.Join(wd, "testdata", "schema_postgres_rls.sql")
	for _, p := range []string{schema, template} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("missing %s -- run `make sync-schema`", p)
		}
	}

	c, err := tcpostgres.Run(ctx,
		"pgvector/pgvector:pg17",
		tcpostgres.WithDatabase("ogham_test"),
		tcpostgres.WithUsername("ogham"),
		tcpostgres.WithPassword("ogham"),
		tcpostgres.WithInitScripts(schema),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("launch pgvector: %v", err)
	}
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = c.Terminate(shutdown)
	})

	if err := c.CopyFileToContainer(ctx, template, "/tmp/schema_postgres_rls.sql", 0o644); err != nil {
		t.Fatalf("copy template: %v", err)
	}
	code, out, err := c.Exec(ctx, []string{
		"psql", "-U", "ogham", "-d", "ogham_test", "-X", "-q",
		"-v", "ON_ERROR_STOP=1", "-v", "default_tenant=" + rlsTenantA,
		"-f", "/tmp/schema_postgres_rls.sql",
	}, tcexec.Multiplexed())
	if err != nil || code != 0 {
		b, _ := io.ReadAll(out)
		t.Fatalf("apply template: exit %d, err %v\n%s", code, err, b)
	}

	admin, err = c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for role, tenant := range map[string]string{"tenant_a": rlsTenantA, "tenant_b": rlsTenantB} {
		if _, err := conn.Exec(ctx, "SELECT ogham_add_tenant($1, 'pw', $2::uuid)", role, tenant); err != nil {
			t.Fatalf("ogham_add_tenant(%s): %v", role, err)
		}
	}
	return admin, withUser(t, admin, "tenant_a"), withUser(t, admin, "tenant_b")
}

func withUser(t *testing.T, dsn, user string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, "pw")
	return u.String()
}

func rlsCfg(dsn string) *Config {
	cfg := &Config{Profile: "shared"}
	cfg.Database.Backend = "postgres"
	cfg.Database.URL = dsn
	return cfg
}

// Two tenants set a TTL on the SAME profile name. Under the template that is
// two rows, one per tenant, and each tenant reads back only its own.
// Break-the-fix: with ON CONFLICT (profile) in profiles.go the first Set
// fails with "there is no unique or exclusion constraint matching the ON
// CONFLICT specification".
func TestPG_TenantIsolation_ProfileTTL(t *testing.T) {
	admin, dsnA, dsnB := rlsDSNs(t)
	ctx := context.Background()

	for _, tc := range []struct {
		dsn string
		ttl int
	}{{dsnA, 7}, {dsnB, 30}} {
		// Twice each: the second call must take the DO UPDATE branch.
		for i := 0; i < 2; i++ {
			if _, err := SetProfileTTL(ctx, rlsCfg(tc.dsn), "shared", tc.ttl); err != nil {
				t.Fatalf("SetProfileTTL(ttl=%d, call %d): %v", tc.ttl, i+1, err)
			}
		}
	}

	for _, tc := range []struct {
		dsn  string
		want int
	}{{dsnA, 7}, {dsnB, 30}} {
		got, err := GetProfileTTL(ctx, rlsCfg(tc.dsn), "shared")
		if err != nil {
			t.Fatalf("GetProfileTTL: %v", err)
		}
		if got == nil || got.TTLDays == nil || *got.TTLDays != tc.want {
			t.Fatalf("tenant read %v, want ttl %d", got, tc.want)
		}
	}

	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	// The admin here is the container superuser, which bypasses RLS.
	var n int
	if err := conn.QueryRow(ctx,
		"SELECT count(*) FROM profile_settings WHERE profile = 'shared'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatal(fmt.Sprintf("profile_settings rows for 'shared' = %d, want 2 (one per tenant)", n))
	}
}
