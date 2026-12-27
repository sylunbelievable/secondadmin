package db

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/vector"
	"gorm.io/gorm"
)

// Only the generated database is migrated and dropped. The supplied login
// must have CREATEDB and permission to install both extensions.
func freshDatabase(t *testing.T) string {
	raw := os.Getenv("TEST_PG_ADMIN_DSN")
	if raw == "" {
		raw = os.Getenv("TEST_PG_DSN")
	}
	if raw == "" {
		t.Skip("set TEST_PG_ADMIN_DSN or TEST_PG_DSN")
	}
	cc, _, err := CanonicalizeDSN(raw)
	if err != nil {
		t.Fatal(err)
	}
	admin := stdlib.OpenDB(*cc)
	t.Cleanup(func() { admin.Close() })
	name := "phase1_" + strings.ToLower(rand.Text())
	quoted := pgx.Identifier{name}.Sanitize()
	dsn := override(t, raw, map[string]string{"dbname": name})
	target, _, err := CanonicalizeDSN(dsn)
	if err != nil || target.Database != name {
		t.Fatal("cannot isolate test database")
	}
	if _, err = admin.ExecContext(t.Context(), "CREATE DATABASE "+quoted+" TEMPLATE template0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP DATABASE "+quoted); err != nil {
			t.Error(err)
		}
	})
	return dsn
}

// Overrides are generated safe tokens, never arbitrary connection values.
func override(t *testing.T, raw string, values map[string]string) string {
	if strings.HasPrefix(raw, "postgres://") || strings.HasPrefix(raw, "postgresql://") {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal("invalid URI")
		}
		q := u.Query()
		for k, v := range values {
			if k == "dbname" {
				u.Path = "/" + v
				u.RawPath = ""
				q.Del("database")
				q.Del("dbname")
			} else {
				q.Set(k, v)
			}
		}
		u.RawQuery = q.Encode()
		return u.String()
	}
	for k, v := range values {
		raw += " " + k + "=" + v
	}
	return raw
}

func TestPostgreSQL(t *testing.T) {
	dsn := freshDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cfg := config.Database{
		WriteDSN: dsn, MaxOpenConnections: 4, MaxIdleConnections: 2,
		ProbeInterval: 500 * time.Millisecond, ProbeTimeout: 300 * time.Millisecond,
	}
	if d, err := OpenDatabase(ctx, cfg); err == nil {
		d.Close()
		t.Fatal("vector hook unexpectedly succeeded before migration")
	}
	plain, err := OpenDatabase(ctx, cfg, WithRegisterVector(false))
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.Close(); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"up", "status", "down", "up"} {
		if err := Migrate(ctx, dsn, cmd); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("single", func(t *testing.T) {
		cc, _, _ := CanonicalizeDSN(dsn)
		equivalent := override(t, dsn, map[string]string{"port": fmt.Sprint(cc.Port)})
		for _, reads := range [][]string{nil, {equivalent, " ", dsn}} {
			cfg := cfg
			cfg.ReadDSNs = reads
			d, err := OpenDatabase(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if d.Mode() != "single" || d.primary != d.read || len(d.read.Plugins) != 0 || len(d.pools) != 1 {
				t.Fatal("did not collapse")
			}
			if ok, _ := probe(ctx, d.PrimarySQLDB(), d.PrimarySQLDB(), 1024); ok {
				t.Fatal("lag check accepted a non-recovering server")
			}
			var n int
			if err := d.PrimarySQLDB().QueryRowContext(ctx, "SELECT count(*) FROM pg_extension WHERE extname IN ('vector','pg_trgm')").Scan(&n); err != nil || n != 2 {
				t.Fatal(n, err)
			}
		}
	})
	t.Run("HNSW", func(t *testing.T) {
		d, err := OpenDatabase(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		err = d.WithTx(ctx, func(tx *gorm.DB) error {
			if err := SetTxTenantRLS(ctx, tx, 91); err != nil {
				return err
			}
			for _, sql := range []string{"CREATE TEMP TABLE items (id int, embedding vector(3)) ON COMMIT DROP", "CREATE INDEX ON items USING hnsw (embedding vector_cosine_ops)"} {
				if err := tx.Exec(sql).Error; err != nil {
					return err
				}
			}
			v := vector.New([]float32{1, 0, 0})
			if err := tx.Exec("INSERT INTO items VALUES (1, ?), (2, ?)", v, vector.New([]float32{0, 1, 0})).Error; err != nil {
				return err
			}
			if err := vector.WithHNSWSearch(tx, 64, true); err != nil {
				return err
			}
			var id int
			var ef, scan, tenant string
			if err := tx.Raw("SELECT id,current_setting('hnsw.ef_search'),current_setting('hnsw.iterative_scan'),current_setting('app.tenant_id') FROM items ORDER BY "+vector.CosineDistanceExpr("embedding")+" LIMIT 1", v).Row().Scan(&id, &ef, &scan, &tenant); err != nil {
				return err
			}
			if id != 1 || ef != "64" || scan != "relaxed_order" || tenant != "91" {
				return fmt.Errorf("unexpected result %d %s %s %s", id, ef, scan, tenant)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("offline_recovery_and_probe_gap", func(t *testing.T) {
		cc, _, _ := CanonicalizeDSN(dsn)
		network, addr := pgconn.NetworkAddress(cc.Host, cc.Port)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		local := ln.Addr().String()
		ln.Close()
		_, port, _ := net.SplitHostPort(local)
		replica := override(t, dsn, map[string]string{"host": "127.0.0.1", "port": port, "application_name": "phase1_proxy"})
		cfg.ReadDSNs = []string{replica, replica}
		m := metrics.NewRegistry()
		d, err := OpenDatabase(ctx, cfg, WithMetrics(m))
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if d.Mode() != "split" || d.ReplicaCount() != 1 || len(d.primary.Plugins) != 0 || len(d.pools) != 2 {
			t.Fatal("unexpected pool plan")
		}
		for _, pool := range d.pools {
			if pool.Stats().MaxOpenConnections != 4 {
				t.Fatal("pool limits")
			}
		}
		var name string
		query := func(db *gorm.DB) error { return db.Raw("SELECT current_setting('application_name')").Row().Scan(&name) }
		checkPrimary := func() {
			t.Helper()
			if err := d.PingPrimary(ctx); err != nil {
				t.Fatal(err)
			}
			if err := query(d.Read(ctx)); err != nil || name == "phase1_proxy" {
				t.Fatal("expected writer", err)
			}
		}
		wait := func(predicate func(ReplicaStatus) bool) {
			t.Helper()
			deadline := time.Now().Add(8 * time.Second)
			for !predicate(d.ReplicaStatuses()[0]) {
				if time.Now().After(deadline) {
					t.Fatal(d.ReplicaStatuses())
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		wait(func(s ReplicaStatus) bool { return !s.LastProbe.IsZero() && !s.Healthy })
		checkPrimary()
		stop := startProxy(t, local, network, addr)
		defer stop()
		wait(func(s ReplicaStatus) bool { return s.ConsecutiveOK == 1 && !s.Healthy })
		checkPrimary()
		wait(func(s ReplicaStatus) bool { return s.Healthy })
		if err := query(d.Read(ctx)); err != nil || name != "phase1_proxy" {
			t.Fatal("expected replica", err)
		}
		stop()
		calls := 0
		err = d.ReadWithFallback(ctx, func(db *gorm.DB) error { calls++; return query(db) })
		if err != nil || calls != 2 || name == "phase1_proxy" {
			t.Fatal("retry", calls, err)
		}
		wait(func(s ReplicaStatus) bool { return !s.Healthy && s.ConsecutiveOK == 0 })
		checkPrimary()
	})
}

func startProxy(t *testing.T, local, network, addr string) func() {
	ln, err := net.Listen("tcp", local)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var clients sync.Map
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			clients.Store(client, true)
			wg.Go(func() {
				defer clients.Delete(client)
				defer client.Close()
				server, err := net.DialTimeout(network, addr, time.Second)
				if err != nil {
					return
				}
				defer server.Close()
				wg.Go(func() { io.Copy(client, server); client.Close() })
				io.Copy(server, client)
			})
		}
	}()
	return sync.OnceFunc(func() {
		ln.Close()
		<-done
		clients.Range(func(k, v any) bool { k.(net.Conn).Close(); return true })
		wg.Wait()
	})
}
