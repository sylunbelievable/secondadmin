package auth

import (
	"context"
	"crypto/cipher"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

// Service 统一管理租户与平台认证，两个身份域使用独立会话空间。
type Service struct {
	cfg         config.Auth
	db          *db.DB
	rdb         redis.UniversalClient
	ids         *idgen.Generator
	box         cipher.AEAD
	provider    storage.Provider
	maxFailures int
	window      time.Duration
}

// NewService 复制可信域名映射，避免请求期间修改配置。
func NewService(cfg config.Auth, d *db.DB, r redis.UniversalClient, ids *idgen.Generator) *Service {
	domains := make(map[string]string)
	for host, code := range cfg.TrustedTenantDomains {
		domains[normalize(host)] = normalize(code)
	}
	cfg.TrustedTenantDomains = domains
	return &Service{cfg: cfg, db: d, rdb: r, ids: ids, box: refreshBox(cfg.JWTSecret), maxFailures: 5, window: 15 * time.Minute}
}

func normalize(v string) string { return strings.ToLower(strings.TrimSpace(v)) }

type tenantSummary struct {
	Plan           string     `json:"plan"`
	SessionVersion int64      `json:"-"`
	ID             uint64     `json:"id,string"`
	Code           string     `json:"code"`
	Name           string     `json:"name"`
	Status         int        `json:"status"`
	ExpiresAt      *time.Time `json:"expiresAt"`
}
type account struct {
	Avatar                              Avatar `gorm:"serializer:json"`
	SessionVersion                      int64
	ID                                  uint64
	Username, DisplayName, PasswordHash string
	PasswordChangedAt                   time.Time
	Status                              int
}
type identity struct {
	Avatar      Avatar         `json:"avatar"`
	AvatarURL   string         `json:"avatarUrl,omitempty"`
	Principal   Principal      `json:"principal"`
	DisplayName string         `json:"displayName"`
	Tenant      *tenantSummary `json:"tenant,omitempty"`
}
type loginInput struct {
	TenantCode string `json:"tenantCode"`
	Username   string `json:"username" required:"true"`
	Password   string `json:"password" required:"true"`
	DeviceID   string `json:"deviceId"`
}

func (s *Service) resolve(ctx context.Context, host, code string) (uint64, error) {
	code = normalize(code)
	if normalize(s.cfg.TenancyMode) == config.TenancySingle {
		single := normalize(s.cfg.SingleTenantCode)
		if single == "" {
			return 0, apperr.BadRequest("", "invalid tenant")
		}
		// 单租户模式自动绑定固定默认租户，禁止切换到其他租户编码。
		if code == "" {
			code = single
		} else if code != single {
			return 0, apperr.BadRequest("", "invalid tenant")
		}
	} else {
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		mapped := s.cfg.TrustedTenantDomains[normalize(host)]
		if code == "" {
			code = mapped
		}
		if code == "" || mapped != "" && code != mapped {
			return 0, apperr.BadRequest("", "invalid tenant")
		}
	}
	var t tenantSummary
	err := s.db.WithPrimary(db.WithSystemBypass(ctx, "auth_login")).Table("sys_tenants").Where("code = ?", code).Take(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, apperr.BadRequest("", "invalid tenant")
	}
	return t.ID, err
}

// 主库事务设置租户 RLS，系统旁路只用于平台或登录入口。
func (s *Service) transaction(ctx context.Context, tid uint64, fn func(*gorm.DB) error) error {
	if tid == 0 {
		ctx = db.WithSystemBypass(ctx, "platform_auth")
	} else {
		ctx = db.WithTenant(ctx, tid)
	}
	return s.db.WithTx(ctx, fn)
}

// 以租户和用户双重条件读取，行共享锁将签发与停用、密码修改串行化。
func lookup(tx *gorm.DB, tid, uid uint64, name string) (account, *tenantSummary, error) {
	var a account
	var t *tenantSummary
	q := tx.Clauses(clause.Locking{Strength: "SHARE"})
	if tid != 0 {
		t = &tenantSummary{}
		if err := q.Table("sys_tenants").Where("id = ?", tid).Take(t).Error; err != nil {
			return a, nil, authError(err)
		}
		q = tx.Clauses(clause.Locking{Strength: "SHARE"}).Table("sys_users").Where("tenant_id = ?", tid)
	} else {
		q = q.Table("sys_platform_admins")
	}
	if uid != 0 {
		q = q.Where("id = ?", uid)
	} else {
		q = q.Where("username = ?", name)
	}
	if err := q.Take(&a).Error; err != nil {
		return a, t, authError(err)
	}
	if a.Status != 1 || t != nil && (t.Status != 1 || t.ExpiresAt != nil && !t.ExpiresAt.After(time.Now())) {
		return a, t, apperr.Unauthorized("")
	}
	return a, t, nil
}

func authError(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return apperr.Unauthorized("")
	}
	return err
}

func (a account) versions(t *tenantSummary) sessionVersions {
	v := sessionVersions{Version: a.PasswordChangedAt.UnixNano(), UserVersion: a.SessionVersion}
	if t != nil {
		v.TenantVersion = t.SessionVersion
	}
	return v
}

// 懒加载与 bcrypt.DefaultCost 一致的虚拟口令散列，用于在账号不存在时平衡比对耗时。
var dummyHash = sync.OnceValue(func() []byte {
	h, err := bcrypt.GenerateFromPassword([]byte("secondadmin-dummy-timing-guard"), bcrypt.DefaultCost)
	if err != nil {
		panic(err)
	}
	return h
})

func matches(a account, pw string) bool {
	if len(pw) == 0 || len(pw) > 72 {
		return false
	}
	if a.PasswordHash == "" {
		_ = bcrypt.CompareHashAndPassword(dummyHash(), []byte(pw))
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(a.PasswordHash), []byte(pw)) == nil
}

func (s *Service) login(ctx context.Context, in loginInput, platform bool) (Tokens, error) {
	r := exchangeFrom(ctx).request
	name := strings.TrimSpace(in.Username)
	if name == "" || utf8.RuneCountInString(name) > maxLoginUsernameRunes || len(name) > maxLoginUsernameBytes {
		return Tokens{}, apperr.Unauthorized("")
	}
	var tid uint64
	if !platform {
		var err error
		tid, err = s.resolve(ctx, r.Host, in.TenantCode)
		if err != nil {
			return Tokens{}, err
		}
		ctx = db.WithSystemBypass(ctx, "auth_login")
	}
	var out Tokens
	var denied, locked bool
	err := s.transaction(ctx, tid, func(tx *gorm.DB) error {
		a, t, err := lookup(tx, tid, 0, name)
		if err != nil && apperr.From(err).HTTPStatus != 401 {
			return err
		}
		// 不存在的账号使用相同的固定长度失败计数键与锁定响应。
		key := failureKey(tid, name)
		unavailable := err != nil
		locked, err = s.locked(ctx, key, "check")
		if err != nil {
			return err
		}
		if !locked {
			// 无论账号是否存在或停用均执行一次 bcrypt 比对，消除基于耗时的账号枚举侧信道。
			matched := matches(a, in.Password)
			denied = unavailable || !matched
			action := "success"
			if denied {
				action = "failure"
			}
			locked, err = s.locked(ctx, key, action)
			if err != nil {
				return err
			}
		}
		if locked && platform && a.ID != 0 {
			// 平台无租户编号，锁定记录进入平台审计表。
			return tx.Exec(`INSERT INTO sys_platform_audit_logs(id,actor_id,action,reason,request_id,client_ip,detail)
 VALUES(?,?,'login.locked','账号已锁定',?,?,'{"status":2,"message":"账号已锁定"}')`, s.ids.Next(), a.ID, logger.RequestIDFromContext(ctx), middleware.ClientIPFromContext(ctx)).Error
		}
		if !platform {
			// 登录失败也提交日志，避免错误返回导致事务回滚。
			status := 1
			message := ""
			if locked {
				message = "账号已锁定"
			}
			if denied || locked {
				status = 2
			}
			if err := tx.Exec(`INSERT INTO sys_login_logs(id,tenant_id,user_id,username,status,message,client_ip,user_agent,request_id)
VALUES(?,?,NULLIF(?::bigint,0),?,?,?,?,?,?)`, s.ids.Next(), tid, a.ID, name, status, message, middleware.ClientIPFromContext(ctx), r.UserAgent(), logger.RequestIDFromContext(ctx)).Error; err != nil {
				return err
			}
		}
		if denied || locked {
			return nil
		}
		p := Principal{TenantID: tid, UserID: a.ID, Username: a.Username, SessionID: newSID(), IsPlatformAdmin: platform}
		out, err = s.issue(p, a.versions(t))
		if err != nil {
			return err
		}
		out.Tenant = t
		return s.create(ctx, p, a.versions(t), in.DeviceID, out.RefreshToken)
	})
	if err != nil {
		return Tokens{}, err
	}
	if locked {
		return Tokens{}, &apperr.Error{HTTPStatus: http.StatusTooManyRequests, Code: "ACCOUNT_LOCKED", Message: "登录失败次数过多，账号已临时锁定，请稍后再试或联系管理员解锁"}
	}
	if denied {
		return Tokens{}, apperr.Unauthorized("")
	}
	s.cookies(ctx, out)
	return out, nil
}

// 每次访问和刷新均复核主库状态与密码版本，防止 Redis 撤销失败后继续使用旧身份。
func (s *Service) current(ctx context.Context, p Principal, ver sessionVersions) (identity, error) {
	me := identity{Principal: p}
	err := s.transaction(ctx, p.TenantID, func(tx *gorm.DB) error {
		a, t, err := lookup(tx, p.TenantID, p.UserID, "")
		if err != nil {
			return err
		}
		if a.versions(t) != ver {
			return apperr.Unauthorized("")
		}
		me.DisplayName = a.DisplayName
		me.Avatar = a.Avatar
		me.Tenant = t
		return nil
	})
	if err != nil && apperr.From(err).HTTPStatus == 401 {
		_ = s.RevokeSession(ctx, p)
	}
	return me, err
}

// ValidateActiveSession 复核长连接绑定的会话是否仍在 Redis 中有效且主库账号/租户状态及版本未变更。
// 用于 SSE 事件流在每次投递和保活前确认身份，确保登出、撤销、改密或停用后立即断开。
func (s *Service) ValidateActiveSession(ctx context.Context, p Principal) error {
	if p.UserID == 0 || p.SessionID == "" || p.IsPlatformAdmin != (p.TenantID == 0) {
		return apperr.Unauthorized("")
	}
	stored, ver, err := s.session(ctx, p.TenantID, p.SessionID)
	if err != nil {
		return err
	}
	if stored.UserID != p.UserID || stored.TenantID != p.TenantID || stored.IsImpersonation != p.IsImpersonation || stored.IsPlatformAdmin != p.IsPlatformAdmin {
		return apperr.Unauthorized("")
	}
	_, err = s.current(ctx, stored, ver)
	return err
}

type passwordInput struct {
	Old string `json:"oldPassword" required:"true"`
	New string `json:"newPassword" required:"true"`
}

func (s *Service) changePassword(ctx context.Context, in passwordInput) error {
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.IsImpersonation || p.IsPlatformAdmin {
		return apperr.Forbidden("")
	}
	if utf8.RuneCountInString(in.New) < 8 || len(in.New) > 72 {
		return apperr.BadRequest("", "invalid password length")
	}
	err := s.transaction(ctx, p.TenantID, func(tx *gorm.DB) error {
		var a account
		if err := tx.Table("sys_users").Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id=? AND id=? AND status=1", p.TenantID, p.UserID).Take(&a).Error; err != nil {
			return authError(err)
		}
		if !matches(a, in.Old) {
			return apperr.Unauthorized("")
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(in.New), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		return tx.Exec("UPDATE sys_users SET password_hash=?,session_version=session_version+1,password_changed_at=now(),updated_at=now() WHERE tenant_id=? AND id=?", string(hash), p.TenantID, p.UserID).Error
	})
	if err != nil {
		return err
	}
	s.cookies(ctx, Tokens{})
	return s.RevokeUserSessions(ctx, p.TenantID, p.UserID)
}

type impersonationInput struct {
	Password string `json:"password" required:"true"`
	TenantID uint64 `json:"targetTenantId,string" required:"true"`
	UserID   uint64 `json:"targetUserId,string" required:"true"`
	Reason   string `json:"reason" required:"true"`
}

func (s *Service) impersonate(ctx context.Context, in impersonationInput) (Tokens, error) {
	admin, ok := PrincipalFromContext(ctx)
	if !ok || !admin.IsPlatformAdmin {
		return Tokens{}, apperr.Forbidden("")
	}
	reason := strings.TrimSpace(in.Reason)
	if in.TenantID == 0 || in.UserID == 0 || utf8.RuneCountInString(reason) < 4 {
		return Tokens{}, apperr.BadRequest("", "invalid target or reason")
	}
	var out Tokens
	err := s.transaction(ctx, in.TenantID, func(tx *gorm.DB) error {
		a, _, err := lookup(tx, 0, admin.UserID, "")
		if err != nil {
			return err
		}
		if !matches(a, in.Password) {
			return apperr.Forbidden("")
		}
		u, t, err := lookup(tx, in.TenantID, in.UserID, "")
		if err != nil {
			return err
		}
		// 审计保留真实操作人与目标用户，事务提交成功前不向调用方返回凭证。
		if err := tx.Exec(`INSERT INTO sys_platform_audit_logs(id,actor_id,action,target_tenant_id,subject_user_id,reason,client_ip,request_id)
VALUES(?,?,'impersonate',?,?,?,?,?)`, s.ids.Next(), a.ID, in.TenantID, u.ID, reason, middleware.ClientIPFromContext(ctx), logger.RequestIDFromContext(ctx)).Error; err != nil {
			return err
		}
		p := Principal{UserID: u.ID, TenantID: in.TenantID, SessionID: newSID(), Username: u.Username, IsImpersonation: true, ActorPlatformAdminID: a.ID, ImpersonationReason: reason}
		out, err = s.issue(p, u.versions(t))
		if err != nil {
			return err
		}
		return s.create(ctx, p, u.versions(t), "", "")
	})
	if err != nil {
		return Tokens{}, err
	}
	return out, nil
}
