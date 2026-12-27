package db

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrTenantRequired = errors.New("tenant required")
var ErrTenantMismatch = errors.New("tenant mismatch")

type tenantKey struct{}
type bypassKey struct{}

func WithTenant(ctx context.Context, id uint64) context.Context {
	return context.WithValue(ctx, tenantKey{}, id)
}

func TenantFromContext(ctx context.Context) (uint64, bool) {
	id, ok := ctx.Value(tenantKey{}).(uint64)
	return id, ok && id != 0
}

func WithSystemBypass(ctx context.Context, reason string) context.Context {
	return context.WithValue(ctx, bypassKey{}, strings.TrimSpace(reason))
}

func SystemBypassFromContext(ctx context.Context) (string, bool) {
	s, ok := ctx.Value(bypassKey{}).(string)
	return s, ok && s != ""
}

func tenantFilter(id uint64) clause.Eq {
	return clause.Eq{Column: clause.Column{Table: clause.CurrentTable, Name: "tenant_id"}, Value: id}
}

func TenantScope(ctx context.Context) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if _, ok := SystemBypassFromContext(ctx); ok {
			return db
		}
		id, ok := TenantFromContext(ctx)
		if !ok {
			db.AddError(ErrTenantRequired)
			return db
		}
		return db.Where(tenantFilter(id))
	}
}

// RegisterTenantCallbacks guards ORM operations. Raw SQL requires explicit
// scoping or database RLS, as it bypasses model callbacks.
func RegisterTenantCallbacks(root *gorm.DB, tenantTables map[string]struct{}) error {
	tables := maps.Clone(tenantTables)
	guard := func(op string) func(*gorm.DB) {
		return func(db *gorm.DB) {
			s := db.Statement
			_, guarded := tables[s.Table]
			if !guarded && s.Schema != nil {
				_, guarded = tables[s.Schema.Table]
			}
			if !guarded || db.Error != nil {
				return
			}
			if _, ok := SystemBypassFromContext(s.Context); ok {
				return
			}
			id, ok := TenantFromContext(s.Context)
			if !ok {
				db.AddError(ErrTenantRequired)
				return
			}
			if op != "create" {
				s.AddClause(clause.Where{Exprs: []clause.Expression{tenantFilter(id)}})
			}
			if op == "create" {
				if err := checkOnConflict(s); err != nil {
					db.AddError(err)
					return
				}
			}
			if op == "create" || op == "update" {
				// GORM can replace ReflectValue with Model before update callbacks.
				// Inspect Dest to catch tenant changes in Updates(map[...]).
				columns, restricted := s.SelectAndOmitColumns(op == "create", op == "update")
				selected, explicit := columns["tenant_id"]
				if op == "create" && (explicit || restricted) && !selected {
					db.AddError(ErrTenantMismatch)
					return
				}
				db.AddError(checkTenant(s, reflect.ValueOf(s.Dest), id, op == "create"))
			}
		}
	}
	cb := root.Callback()
	return errors.Join(
		cb.Query().Before("gorm:query").Register("tenant:query", guard("query")),
		cb.Row().Before("gorm:row").Register("tenant:row", guard("row")),
		cb.Update().Before("gorm:update").Register("tenant:update", guard("update")),
		cb.Delete().Before("gorm:delete").Register("tenant:delete", guard("delete")),
		cb.Create().Before("gorm:create").Register("tenant:create", guard("create")),
	)
}

func checkOnConflict(s *gorm.Statement) error {
	c, ok := s.Clauses["ON CONFLICT"]
	if !ok {
		return nil
	}
	oc, ok := c.Expression.(clause.OnConflict)
	if !ok {
		return ErrTenantMismatch
	}
	if oc.DoNothing {
		return nil
	}
	// Reject UpdateAll (can overwrite tenant_id) and named OnConstraint (takes precedence over Columns
	// in GORM and cannot be statically verified as tenant-scoped).
	if oc.UpdateAll || strings.TrimSpace(oc.OnConstraint) != "" {
		return ErrTenantMismatch
	}
	// Reject empty DoUpdates when DoNothing is false because GORM still emits DO UPDATE.
	if len(oc.DoUpdates) == 0 {
		return ErrTenantMismatch
	}
	// Require tenant_id in conflict target columns so upserts cannot cross-tenant overwrite.
	hasTenantCol := false
	for _, col := range oc.Columns {
		if strings.EqualFold(col.Name, "tenant_id") {
			hasTenantCol = true
			break
		}
	}
	if !hasTenantCol {
		return ErrTenantMismatch
	}
	// Reject any DoUpdates assignment that targets tenant_id.
	for _, assign := range oc.DoUpdates {
		if strings.EqualFold(assign.Column.Name, "tenant_id") {
			return ErrTenantMismatch
		}
	}
	return nil
}

func checkTenant(s *gorm.Statement, v reflect.Value, id uint64, create bool) error {
	v = reflect.Indirect(v)
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			if err := checkTenant(s, v.Index(i), id, create); err != nil {
				return err
			}
		}
		return nil
	case reflect.Map:
		m, ok := v.Interface().(map[string]any)
		if !ok || m == nil {
			return ErrTenantMismatch
		}
		for k, value := range m {
			if k == "tenant_id" || k == "TenantID" {
				if !matchesTenant(value, id, create) {
					return ErrTenantMismatch
				}
				if create {
					delete(m, k)
				}
			}
		}
		if create {
			m["tenant_id"] = id
		}
		return nil
	case reflect.Struct:
		if s.Schema == nil || s.Schema.ModelType != v.Type() {
			return ErrTenantMismatch
		}
		field := s.Schema.LookUpField("tenant_id")
		if field == nil {
			return ErrTenantMismatch
		}
		value, zero := field.ValueOf(s.Context, v)
		if !zero && !matchesTenant(value, id, false) {
			return ErrTenantMismatch
		}
		if zero && !create {
			cols, _ := s.SelectAndOmitColumns(false, true)
			if cols["tenant_id"] {
				return ErrTenantMismatch
			}
		}
		if zero && create {
			if !v.CanAddr() {
				return gorm.ErrInvalidValue
			}
			return field.Set(s.Context, v, id)
		}
		return nil
	}
	return ErrTenantMismatch
}

func matchesTenant(value any, id uint64, allowZero bool) bool {
	v := reflect.Indirect(reflect.ValueOf(value))
	if v.CanUint() {
		return v.Uint() == id || allowZero && v.Uint() == 0
	}
	if v.CanInt() {
		return v.Int() > 0 && uint64(v.Int()) == id || allowZero && v.Int() == 0
	}
	return false
}

func SetTxTenantRLS(ctx context.Context, tx *gorm.DB, tenantID uint64) error {
	if tenantID == 0 {
		return ErrTenantRequired
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return errors.New("tenant RLS requires a transaction")
	}
	return tx.WithContext(ctx).Exec("SELECT set_config('app.tenant_id', ?, true)", strconv.FormatUint(tenantID, 10)).Error
}
