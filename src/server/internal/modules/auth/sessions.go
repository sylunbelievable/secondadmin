package auth

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

// SessionInfo 仅公开会话展示信息，不返回令牌摘要和安全版本。
type SessionInfo struct {
	SessionID           string    `json:"sessionId"`
	UserID              uint64    `json:"userId,string"`
	Username            string    `json:"username"`
	DeviceID            string    `json:"deviceId"`
	ClientIP            string    `json:"clientIp"`
	UserAgent           string    `json:"userAgent"`
	CreatedAt           time.Time `json:"createdAt"`
	LastSeenAt          time.Time `json:"lastSeenAt"`
	IsCurrent           bool      `json:"isCurrent"`
	IsImpersonation     bool      `json:"isImpersonation"`
	ImpersonationReason string    `json:"impersonationReason,omitempty"`
}

type sessionQuery struct {
	system.Pagination
	UserID  uint64 `query:"userId"`
	Keyword string `query:"keyword"`
}
type sessionID struct {
	SessionID string `path:"sessionId"`
}
type kickInput struct {
	UserID    uint64 `path:"userId"`
	SessionID string `path:"sessionId"`
}

// RegisterSessionAdminRoutes 在租户管理员鉴权链配置完毕后注册在线会话管理。
func (s *Service) RegisterSessionAdminRoutes(r *httpapi.Registry) error {
	return errors.Join(
		httpapi.Handle(r, httpapi.Operation{ID: "sessionList", Method: "GET", Path: "/api/v1/sessions", Access: httpapi.AccessTenantAdmin, Tags: []string{"session"}}, s.listSessions),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "sessionKick", Method: "DELETE", Path: "/api/v1/sessions/{userId}/{sessionId}", Access: httpapi.AccessTenantAdmin, Tags: []string{"session"}}, s.kick),
	)
}

func (s *Service) personalSessions(ctx context.Context) ([]SessionInfo, error) {
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.UserID == 0 {
		return nil, apperr.Unauthorized("")
	}
	return s.sessions(ctx, p, p.UserID, "")
}

func (s *Service) listSessions(ctx context.Context, in sessionQuery) (system.Page[SessionInfo], error) {
	var out system.Page[SessionInfo]
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.TenantID == 0 {
		return out, apperr.Forbidden("")
	}
	if in.Page == 0 {
		in.Page = 1
	}
	if in.PageSize == 0 {
		in.PageSize = 20
	}
	if in.Page < 1 || in.Page > 1e9 || in.PageSize < 1 || in.PageSize > 200 {
		return out, system.Invalid("分页参数无效")
	}
	items, err := s.sessions(ctx, p, in.UserID, normalize(in.Keyword))
	if err != nil {
		return out, err
	}
	slices.SortStableFunc(items, func(a, b SessionInfo) int { return b.LastSeenAt.Compare(a.LastSeenAt) })
	start := min((in.Page-1)*in.PageSize, len(items))
	return system.Page[SessionInfo]{Items: items[start:min(start+in.PageSize, len(items))], Total: int64(len(items)), Page: in.Page, PageSize: in.PageSize}, nil
}

// 个人索引按创建时间倒序，租户索引按成员排序以稳定分页。
func (s *Service) sessions(ctx context.Context, p Principal, uid uint64, kw string) ([]SessionInfo, error) {
	index := keys(Principal{TenantID: p.TenantID, UserID: uid})
	var members []string
	var err error
	if uid != 0 {
		members, err = s.rdb.ZRevRange(ctx, index[1], 0, -1).Result()
	} else {
		members, err = s.rdb.SMembers(ctx, index[2]).Result()
		slices.Sort(members)
	}
	if err != nil {
		return nil, err
	}
	items := []SessionInfo{}
	// 分批读取，避免大租户在单条流水线中堆积全部会话哈希。
	for batch := range slices.Chunk(members, 256) {
		type entry struct {
			owner Principal
			hash  *redis.MapStringStringCmd
		}
		entries := make([]entry, 0, len(batch))
		pipe := s.rdb.Pipeline()
		for _, member := range batch {
			owner := Principal{TenantID: p.TenantID, UserID: uid, SessionID: member}
			if uid == 0 {
				raw, sid, ok := strings.Cut(member, ":")
				id, err := strconv.ParseUint(raw, 10, 64)
				if !ok || err != nil || id == 0 {
					continue
				}
				owner.UserID, owner.SessionID = id, sid
			}
			entries = append(entries, entry{owner, pipe.HGetAll(ctx, keys(owner)[0])})
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return nil, err
		}
		for _, e := range entries {
			m := e.hash.Val()
			owner := e.owner
			if len(m) == 0 {
				// 哈希自然过期后同时清理用户和租户索引。
				k := keys(owner)
				pipe.ZRem(ctx, k[1], owner.SessionID)
				if owner.TenantID != 0 {
					pipe.SRem(ctx, k[2], decimal(owner.UserID)+":"+owner.SessionID)
				}
				continue
			}
			if m["tenant_id"] != decimal(owner.TenantID) || m["user_id"] != decimal(owner.UserID) {
				continue
			}
			if kw != "" && !slices.ContainsFunc([]string{m["username"], m["client_ip"], m["device_id"], m["user_agent"]}, func(value string) bool {
				return strings.Contains(normalize(value), kw)
			}) {
				continue
			}
			created, _ := strconv.ParseInt(m["created_at"], 10, 64)
			seen, err := strconv.ParseInt(m["last_seen_at"], 10, 64)
			if err != nil {
				seen = created
			}
			items = append(items, SessionInfo{
				SessionID: owner.SessionID, UserID: owner.UserID, Username: m["username"],
				DeviceID: m["device_id"], ClientIP: m["client_ip"], UserAgent: m["user_agent"],
				CreatedAt: time.Unix(created, 0).UTC(), LastSeenAt: time.Unix(seen, 0).UTC(),
				IsCurrent: owner.SessionID == p.SessionID, IsImpersonation: m["impersonation"] == "1",
				ImpersonationReason: m["reason"],
			})
		}
		if pipe.Len() > 0 {
			if _, err := pipe.Exec(ctx); err != nil {
				return nil, err
			}
		}
	}
	return items, nil
}

func (s *Service) revokePersonal(ctx context.Context, in sessionID) error {
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.IsImpersonation {
		return apperr.Forbidden("")
	}
	if err := s.removeSession(ctx, p.TenantID, p.UserID, in.SessionID); err != nil {
		return err
	}
	if in.SessionID == p.SessionID {
		s.cookies(ctx, Tokens{})
	}
	return nil
}

func (s *Service) revokeOthers(ctx context.Context, _ struct{}) error {
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.IsImpersonation {
		return apperr.Forbidden("")
	}
	return s.revokeUser(ctx, p.TenantID, p.UserID, p.SessionID)
}

func (s *Service) kick(ctx context.Context, in kickInput) error {
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.TenantID == 0 || p.IsImpersonation {
		return apperr.Forbidden("")
	}
	return s.removeSession(ctx, p.TenantID, in.UserID, in.SessionID)
}

func (s *Service) removeSession(ctx context.Context, tid, uid uint64, sid string) error {
	n, err := s.revokeOne(ctx, Principal{TenantID: tid, UserID: uid, SessionID: sid})
	if err == nil && n == 0 {
		return apperr.NotFound("")
	}
	return err
}
