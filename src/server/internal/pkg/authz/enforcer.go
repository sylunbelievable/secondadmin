package authz

import (
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/casbin/casbin/v3"
	"github.com/casbin/casbin/v3/model"
	"golang.org/x/sync/singleflight"
)

var errInvalidID = errors.New("授权编号不能为零")

// 发布后不再修改策略和版本表，读者始终持有同一代完整快照。
type state struct {
	enforcer *casbin.SyncedEnforcer
	versions map[uint64]int64
}

// Authorizer 支持并发鉴权和全量策略热更新，使用后不可复制。
type Authorizer struct {
	store   SnapshotStore
	current atomic.Pointer[state]
	loads   singleflight.Group
	workers sync.WaitGroup
}

// NewAuthorizer 创建鉴权器，首次鉴权时自动加载，也可提前调用 Reload。
func NewAuthorizer(store SnapshotStore) *Authorizer { return &Authorizer{store: store} }

// Reload 合并重叠的全量加载，首个调用提供上下文，失败时保留原快照。
func (a *Authorizer) Reload(ctx context.Context) error {
	_, err, _ := a.loads.Do("snapshot", func() (any, error) {
		snap, err := a.store.LoadSnapshot(ctx)
		if err != nil {
			return nil, err
		}
		next, err := buildState(snap)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a.current.Store(next)
		return nil, nil
	})
	return err
}

func buildState(s Snapshot) (*state, error) {
	m, err := model.NewModelFromString(domainModel)
	if err != nil {
		return nil, err
	}
	e, err := casbin.NewSyncedEnforcer(m)
	if err != nil {
		return nil, err
	}
	if _, ok := s.Versions[0]; ok {
		return nil, errInvalidID
	}
	policies := make([][]string, 0, len(s.Policies))
	for _, p := range s.Policies {
		if p.RoleID == 0 || p.TenantID == 0 {
			return nil, errInvalidID
		}
		policies = append(policies, []string{RoleSubject(p.RoleID), TenantDomain(p.TenantID), p.Path, p.Method})
	}
	bindings := make([][]string, 0, len(s.Bindings))
	for _, b := range s.Bindings {
		if b.UserID == 0 || b.RoleID == 0 || b.TenantID == 0 {
			return nil, errInvalidID
		}
		bindings = append(bindings, []string{UserSubject(b.UserID), RoleSubject(b.RoleID), TenantDomain(b.TenantID)})
	}
	if len(policies) > 0 {
		if _, err = e.AddPoliciesEx(policies); err != nil {
			return nil, err
		}
	}
	if len(bindings) > 0 {
		if _, err = e.AddGroupingPoliciesEx(bindings); err != nil {
			return nil, err
		}
	}
	return &state{enforcer: e, versions: maps.Clone(s.Versions)}, nil
}

func (s *state) covers(id uint64, version int64) bool {
	if s == nil {
		return false
	}
	v, ok := s.versions[id]
	return ok && v >= version
}

// Enforce 每次查主库版本，落后时同步刷新一次。合并到较早的加载时仍须复核，禁止以旧策略放行。
func (a *Authorizer) Enforce(ctx context.Context, tenantID, userID uint64, path, method string) (bool, error) {
	if tenantID == 0 || userID == 0 {
		return false, errInvalidID
	}
	version, err := a.store.TenantPolicyVersion(ctx, tenantID)
	if err != nil {
		return false, err
	}
	current := a.current.Load()
	if !current.covers(tenantID, version) {
		if err := a.Reload(ctx); err != nil {
			return false, err
		}
		current = a.current.Load()
		if !current.covers(tenantID, version) {
			return false, errors.New("租户策略缺失或版本滞后")
		}
	}
	return current.enforcer.Enforce(UserSubject(userID), TenantDomain(tenantID), path, strings.ToUpper(method))
}
