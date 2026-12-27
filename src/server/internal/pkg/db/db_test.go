package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"testing"

	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

func TestCanonicalize(t *testing.T) {
	t.Setenv("PGSSLMODE", "disable")
	key := func(raw string) CanonicalKey {
		t.Helper()
		_, k, err := CanonicalizeDSN(raw)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(fmt.Sprint(k), "sensitive") {
			t.Fatal("credential leaked")
		}
		return k
	}
	a := "postgres://app:sensitive@Db:5432/mydb?options=-c%20x%3DY&search_path=Foo&TimeZone=UTC"
	b := "host=db user=app password=sensitive dbname=mydb port=5432 sslmode=disable timezone=UTC search_path=Foo options='-c x=Y'"
	if key(a) != key(b) {
		t.Fatal("URI and keyword differ")
	}
	if key(a+"&sslmode=require&sslmode=disable") != key(b) {
		t.Fatal("repeated sslmode")
	}
	if key("host=2001:0DB8::1") != key("host=2001:db8:0:0::1") {
		t.Fatal("IPv6")
	}
	for _, change := range [][2]string{{"Foo", "foo"}, {"x=Y", "x=y"}, {"sensitive", "other"}, {"disable", "require"}, {"UTC", "utc"}, {"db ", "db,other "}} {
		if key(b) == key(strings.Replace(b, change[0], change[1], 1)) {
			t.Fatal(change)
		}
	}
	for _, pair := range [][2]string{{"host=/Foo", "host=/foo"}, {"host=a,b", "host=b,a"}, {"sslmode=require", "sslmode=verify-full"}, {"target_session_attrs=primary", "target_session_attrs=standby"}, {"connect_timeout=1", "connect_timeout=2"}, {"default_query_exec_mode=exec", "default_query_exec_mode=simple_protocol"}} {
		if key(pair[0]) == key(pair[1]) {
			t.Fatal(pair)
		}
	}
	for _, raw := range []string{"postgres://app:sensitive@db:bad/mydb", "password=sensitive port=bad", "password='sensitive"} {
		if _, _, err := CanonicalizeDSN(raw); err == nil || strings.Contains(err.Error(), "sensitive") {
			t.Fatal("expected redacted error")
		}
	}
}

func TestDeduplicate(t *testing.T) {
	for i, reads := range [][]string{nil, {" ", "host=DB"}, {"host=db", "host=r", "host=R", "host=s", ""}} {
		p, err := DeduplicateDSNs("host=db", reads)
		if err != nil || len(p.Replicas) != []int{0, 0, 2}[i] || len(p.ReplicaLabels) != len(p.Replicas) {
			t.Fatal(i, err)
		}
	}
}

func TestHealthAwarePolicy(t *testing.T) {
	w, a, b := new(sql.DB), new(sql.DB), new(sql.DB)
	var reasons []string
	p := &HealthAwarePolicy{primary: w, onFallback: func(s string) { reasons = append(reasons, s) }}
	d := &DB{options: options{log: zap.NewNop()}, policy: p, statuses: make([]ReplicaStatus, 2), pools: []*sql.DB{w, a, b}}
	want := func(pool *sql.DB) {
		t.Helper()
		if p.Resolve(nil) != pool {
			t.Fatal("unexpected pool")
		}
	}
	want(w)
	d.recordProbe(0, true, 0)
	want(w)
	d.recordProbe(0, true, 0)
	want(a)
	d.recordProbe(1, true, 0)
	d.recordProbe(1, true, 0)
	want(b)
	want(a)
	d.recordProbe(0, false, 0)
	want(b)
	d.recordProbe(1, false, 0)
	want(w)
	d.recordProbe(0, true, 0)
	want(w)
	d.recordProbe(0, true, 0)
	want(a)
	if len(reasons) != 4 || reasons[0] != "no_healthy_replica" {
		t.Fatal(reasons)
	}
}

func TestReadRetry(t *testing.T) {
	root := dryRoot(t)
	d := DB{primary: root, read: root, policy: &HealthAwarePolicy{}}
	for _, err := range []error{gorm.ErrRecordNotFound, context.Canceled, context.DeadlineExceeded, errors.New("query"), driver.ErrBadConn} {
		calls := 0
		got := d.ReadWithFallback(t.Context(), func(*gorm.DB) error { calls++; return err })
		if got != err || calls == 2 != (err == driver.ErrBadConn) || calls > 2 {
			t.Fatal(err, calls)
		}
	}
}

type tenantRow struct {
	ID       uint64
	TenantID uint64
	Name     string
}

func dryRoot(t *testing.T) *gorm.DB {
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: new(sql.DB)}), &gorm.Config{DisableAutomaticPing: true, SkipDefaultTransaction: true, DryRun: true, Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestTenant(t *testing.T) {
	root := dryRoot(t)
	ctx := WithTenant(t.Context(), 42)
	check := func(q *gorm.DB) {
		t.Helper()
		if q.Error != nil || !strings.Contains(q.Statement.SQL.String(), `"tenant_rows"."tenant_id" =`) || q.Statement.Vars[len(q.Statement.Vars)-1] != uint64(42) {
			t.Fatal(q.Error, q.Statement.SQL.String(), q.Statement.Vars)
		}
	}
	check(root.Scopes(TenantScope(ctx)).Find(&tenantRow{}))
	if !errors.Is(root.Scopes(TenantScope(t.Context())).Find(&tenantRow{}).Error, ErrTenantRequired) {
		t.Fatal("unguarded scope")
	}
	if err := RegisterTenantCallbacks(root, map[string]struct{}{"tenant_rows": {}}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []*gorm.DB{root.Find(&tenantRow{}), root.Delete(&tenantRow{ID: 1}), root.Model(&tenantRow{ID: 1}).Update("name", "a"), root.Create(&tenantRow{}), root.WithContext(WithSystemBypass(t.Context(), " ")).Find(&tenantRow{})} {
		if !errors.Is(q.Error, ErrTenantRequired) {
			t.Fatal(q.Error)
		}
	}
	db := root.WithContext(ctx)
	check(db.Find(&tenantRow{}))
	check(db.Model(&tenantRow{}).Update("name", "ok"))
	check(db.Delete(&tenantRow{}))
	if !errors.Is(db.Model(&tenantRow{}).Update("tenant_id", 12).Error, ErrTenantMismatch) {
		t.Fatal("unsafe tenant change")
	}
	if !errors.Is(db.Omit("TenantID").Create(&tenantRow{}).Error, ErrTenantMismatch) {
		t.Fatal("tenant omitted")
	}
	row := tenantRow{}
	if err := db.Create(&row).Error; err != nil || row.TenantID != 42 {
		t.Fatal(row, err)
	}
	if !errors.Is(db.Create(&[]tenantRow{{TenantID: 42}, {TenantID: 10}}).Error, ErrTenantMismatch) {
		t.Fatal("conflicting tenant")
	}
	// Row/Scan must also fail closed without tenant context.
	var scanned string
	if !errors.Is(root.Model(&tenantRow{}).Select("name").Scan(&scanned).Error, ErrTenantRequired) {
		t.Fatal("unguarded scan/row")
	}
	// Unscoped ON CONFLICT updates must be rejected; tenant-scoped safe updates pass.
	if !errors.Is(db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&tenantRow{ID: 1, Name: "x"}).Error, ErrTenantMismatch) {
		t.Fatal("UpdateAll on conflict accepted")
	}
	if !errors.Is(db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"name"}),
	}).Create(&tenantRow{ID: 1, Name: "x"}).Error, ErrTenantMismatch) {
		t.Fatal("unscoped conflict columns accepted")
	}
	if !errors.Is(db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tenant_id"}, {Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"tenant_id", "name"}),
	}).Create(&tenantRow{ID: 1, Name: "x"}).Error, ErrTenantMismatch) {
		t.Fatal("tenant_id mutation in DoUpdates accepted")
	}
	if !errors.Is(db.Clauses(clause.OnConflict{
		OnConstraint: "global_unique_constraint",
		Columns:      []clause.Column{{Name: "tenant_id"}, {Name: "id"}},
		DoUpdates:    clause.AssignmentColumns([]string{"name"}),
	}).Create(&tenantRow{ID: 1, Name: "x"}).Error, ErrTenantMismatch) {
		t.Fatal("named OnConstraint update accepted")
	}
	if !errors.Is(db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "id"}},
	}).Create(&tenantRow{ID: 1, Name: "x"}).Error, ErrTenantMismatch) {
		t.Fatal("empty DoUpdates without DoNothing accepted")
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&tenantRow{ID: 1, Name: "x"}).Error; err != nil {
		t.Fatalf("explicit DoNothing rejected: %v", err)
	}
	if err := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "tenant_id"}, {Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"name"}),
	}).Create(&tenantRow{ID: 1, Name: "x"}).Error; err != nil {
		t.Fatalf("safe tenant-scoped upsert rejected: %v", err)
	}
	if err := root.WithContext(WithSystemBypass(t.Context(), "maintenance")).Create(&tenantRow{TenantID: 10}).Error; err != nil {
		t.Fatal(err)
	}
}
