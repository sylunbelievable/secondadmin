package authz

import (
	"context"
	"database/sql"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"gorm.io/gorm"
)

// SnapshotStore 提供同一时点的全量策略和主库实时版本。
type SnapshotStore interface {
	LoadSnapshot(context.Context) (Snapshot, error)
	TenantPolicyVersion(context.Context, uint64) (int64, error)
}

// Snapshot 只包含活跃租户、启用角色和启用接口。
type Snapshot struct {
	Versions map[uint64]int64
	Policies []Policy
	Bindings []Binding
}

// Policy 表示租户内角色可访问的接口。
type Policy struct {
	TenantID, RoleID uint64
	Path, Method     string
}

// Binding 表示租户内的用户角色关系。
type Binding struct {
	TenantID, UserID, RoleID uint64
}

// PrimaryDBStore 固定读取主库，避免复制延迟导致撤权滞后。
type PrimaryDBStore struct{ DB *db.DB }

func (s PrimaryDBStore) primary(ctx context.Context) *gorm.DB {
	return s.DB.WithPrimary(db.WithSystemBypass(ctx, "authz_snapshot"))
}

// TenantPolicyVersion 对停用或不存在的租户返回错误。
func (s PrimaryDBStore) TenantPolicyVersion(ctx context.Context, id uint64) (int64, error) {
	if id == 0 {
		return 0, errInvalidID
	}
	var version int64
	err := s.primary(ctx).Raw("SELECT policy_version FROM sys_tenants WHERE id = ? AND status = 1", id).Row().Scan(&version)
	return version, err
}

// LoadSnapshot 在主库只读可重复读事务内按租户读取授权数据，防止新版本号与旧权限混用。
func (s PrimaryDBStore) LoadSnapshot(ctx context.Context) (Snapshot, error) {
	var snap Snapshot
	err := s.primary(ctx).Transaction(func(tx *gorm.DB) error {
		var tenants []struct {
			ID            uint64
			PolicyVersion int64
		}
		if err := tx.Raw("SELECT id, policy_version FROM sys_tenants WHERE status = 1").Scan(&tenants).Error; err != nil {
			return err
		}
		type api struct {
			ID           uint64
			Path, Method string
		}
		var enabled []api
		if err := tx.Raw("SELECT id,path,method FROM sys_apis WHERE status = 1").Scan(&enabled).Error; err != nil {
			return err
		}
		apis := make(map[uint64]api, len(enabled))
		for _, a := range enabled {
			apis[a.ID] = a
		}
		snap.Versions = make(map[uint64]int64, len(tenants))
		for _, t := range tenants {
			snap.Versions[t.ID] = t.PolicyVersion
			if err := db.SetTxTenantRLS(ctx, tx, t.ID); err != nil {
				return err
			}
			var grants []struct{ RoleID, APIID uint64 }
			if err := tx.Raw(`SELECT ra.role_id, ra.api_id FROM sys_role_apis ra
 JOIN sys_roles r ON r.tenant_id=ra.tenant_id AND r.id=ra.role_id AND r.status=1
 WHERE ra.tenant_id=?`, t.ID).Scan(&grants).Error; err != nil {
				return err
			}
			for _, g := range grants {
				if a, ok := apis[g.APIID]; ok {
					snap.Policies = append(snap.Policies, Policy{t.ID, g.RoleID, a.Path, a.Method})
				}
			}
			var bindings []Binding
			if err := tx.Raw(`SELECT ur.tenant_id, ur.user_id, ur.role_id FROM sys_user_roles ur
 JOIN sys_roles r ON r.tenant_id=ur.tenant_id AND r.id=ur.role_id AND r.status=1
 WHERE ur.tenant_id=?`, t.ID).Scan(&bindings).Error; err != nil {
				return err
			}
			snap.Bindings = append(snap.Bindings, bindings...)
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}
