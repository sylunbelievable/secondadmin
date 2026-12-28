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

const (
	maxSessionPageSize   = 200
	maxSessionScanWindow = 2000
)

func (s *Service) personalSessions(ctx context.Context) ([]SessionInfo, error) {
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.UserID == 0 {
		return nil, apperr.Unauthorized("")
	}
	return s.userSessions(ctx, p, p.UserID, "")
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
	if in.Page < 1 || in.Page > 1e9 || in.PageSize < 1 || in.PageSize > maxSessionPageSize {
		return out, system.Invalid("分页参数无效")
	}
	kw := normalize(in.Keyword)
	if in.UserID != 0 {
		items, err := s.userSessions(ctx, p, in.UserID, kw)
		if err != nil {
			return out, err
		}
		slices.SortStableFunc(items, func(a, b SessionInfo) int { return b.LastSeenAt.Compare(a.LastSeenAt) })
		start := min((in.Page-1)*in.PageSize, len(items))
		return system.Page[SessionInfo]{Items: items[start:min(start+in.PageSize, len(items))], Total: int64(len(items)), Page: in.Page, PageSize: in.PageSize}, nil
	}
	return s.tenantSessionsPage(ctx, p, kw, in.Page, in.PageSize)
}

// userSessions 读取单用户设备索引（受 MaxDevices 约束），顺带清理自然过期的成员。
func (s *Service) userSessions(ctx context.Context, p Principal, uid uint64, kw string) ([]SessionInfo, error) {
	index := keys(Principal{TenantID: p.TenantID, UserID: uid})
	members, err := s.rdb.ZRevRange(ctx, index[1], 0, maxSessionScanWindow-1).Result()
	if err != nil {
		return nil, err
	}
	items, _, err := s.hydrateMembers(ctx, p, uid, members, kw)
	return items, err
}

// backfillLegacyTenantSessions 在升级后分批有界回填仅存于旧 SET 索引中的存活会话，
// 通过持久化租户级 SSCAN 游标确保超大规模存量集合在多次有界扫描后收敛到全量覆盖。
func (s *Service) backfillLegacyTenantSessions(ctx context.Context, tid uint64) error {
	k := keys(Principal{TenantID: tid, UserID: 0})
	setKey, zsetKey := k[2], k[3]
	cursorKey := setKey + ":backfill_cursor"
	pipe := s.rdb.Pipeline()
	scardCmd := pipe.SCard(ctx, setKey)
	zcardCmd := pipe.ZCard(ctx, zsetKey)
	cursorCmd := pipe.Get(ctx, cursorKey)
	_, _ = pipe.Exec(ctx)
	if err := scardCmd.Err(); err != nil {
		return err
	}
	if err := zcardCmd.Err(); err != nil {
		return err
	}
	if scardCmd.Val() <= zcardCmd.Val() {
		if cursorCmd.Err() == nil {
			_ = s.rdb.Del(ctx, cursorKey).Err()
		}
		return nil
	}
	var scanCursor uint64
	if raw, err := cursorCmd.Result(); err == nil && raw != "" {
		if parsed, parseErr := strconv.ParseUint(raw, 10, 64); parseErr == nil {
			scanCursor = parsed
		}
	}
	ttl := time.Duration(s.indexTTL()) * time.Second
	scanned := 0
	for scanned < maxSessionScanWindow {
		members, next, err := s.rdb.SScan(ctx, setKey, scanCursor, "", 256).Result()
		if err != nil {
			return err
		}
		if len(members) > 0 {
			scanned += len(members)
			scorePipe := s.rdb.Pipeline()
			scoreCmds := make([]*redis.FloatCmd, len(members))
			for i, member := range members {
				scoreCmds[i] = scorePipe.ZScore(ctx, zsetKey, member)
			}
			_, _ = scorePipe.Exec(ctx)

			type missing struct {
				member string
				owner  Principal
				hash   *redis.MapStringStringCmd
			}
			var toLoad []missing
			loadPipe := s.rdb.Pipeline()
			for i, member := range members {
				if scoreCmds[i].Err() == nil {
					continue
				}
				raw, sid, ok := strings.Cut(member, ":")
				uid, err := strconv.ParseUint(raw, 10, 64)
				if !ok || err != nil || uid == 0 || sid == "" {
					continue
				}
				owner := Principal{TenantID: tid, UserID: uid, SessionID: sid}
				toLoad = append(toLoad, missing{member: member, owner: owner, hash: loadPipe.HGetAll(ctx, keys(owner)[0])})
			}
			if len(toLoad) > 0 {
				if _, err := loadPipe.Exec(ctx); err != nil {
					return err
				}
				writePipe := s.rdb.Pipeline()
				added := false
				for _, item := range toLoad {
					m := item.hash.Val()
					if len(m) == 0 {
						okeys := keys(item.owner)
						writePipe.SRem(ctx, setKey, item.member)
						writePipe.ZRem(ctx, okeys[1], item.owner.SessionID)
						continue
					}
					if m["tenant_id"] != decimal(tid) || m["user_id"] != decimal(item.owner.UserID) {
						continue
					}
					seen, err := strconv.ParseInt(m["last_seen_at"], 10, 64)
					if err != nil {
						seen, _ = strconv.ParseInt(m["created_at"], 10, 64)
					}
					writePipe.ZAddNX(ctx, zsetKey, redis.Z{Score: float64(seen), Member: item.member})
					added = true
				}
				if added {
					writePipe.Expire(ctx, zsetKey, ttl)
				}
				if writePipe.Len() > 0 {
					if _, err := writePipe.Exec(ctx); err != nil {
						return err
					}
				}
			}
		}
		scanCursor = next
		if scanCursor == 0 {
			_ = s.rdb.Del(ctx, cursorKey).Err()
			break
		}
	}
	if scanCursor != 0 {
		if err := s.rdb.Set(ctx, cursorKey, strconv.FormatUint(scanCursor, 10), 15*time.Minute).Err(); err != nil {
			return err
		}
	}
	return nil
}

// tenantSessionsPage 基于按活跃时间排序的租户 ZSET 有界分页，避免加载和排序全租户会话。
func (s *Service) tenantSessionsPage(ctx context.Context, p Principal, kw string, page, pageSize int) (system.Page[SessionInfo], error) {
	out := system.Page[SessionInfo]{Items: []SessionInfo{}, Page: page, PageSize: pageSize}
	if err := s.backfillLegacyTenantSessions(ctx, p.TenantID); err != nil {
		return out, err
	}
	zsetKey := keys(Principal{TenantID: p.TenantID, UserID: 0})[3]
	if kw == "" {
		zcard, err := s.rdb.ZCard(ctx, zsetKey).Result()
		if err != nil {
			return out, err
		}
		offset := int64(page-1) * int64(pageSize)
		if offset >= zcard {
			out.Total = zcard
			return out, nil
		}
		var pruned, scanned int64
		cursor := offset
		step := int64(max(pageSize*2, 64))
		for len(out.Items) < pageSize && scanned < maxSessionScanWindow {
			members, err := s.rdb.ZRevRange(ctx, zsetKey, cursor, cursor+step-1).Result()
			if err != nil {
				return out, err
			}
			if len(members) == 0 {
				break
			}
			scanned += int64(len(members))
			batchItems, batchPruned, err := s.hydrateMembers(ctx, p, 0, members, "")
			if err != nil {
				return out, err
			}
			pruned += batchPruned
			need := pageSize - len(out.Items)
			if len(batchItems) > need {
				batchItems = batchItems[:need]
			}
			out.Items = append(out.Items, batchItems...)
			// 清理过期成员会使 ZSET 索引前移，推进游标时扣减已清理数量避免跳过有效会话。
			cursor += int64(len(members)) - batchPruned
			if int64(len(members)) < step {
				break
			}
		}
		out.Total = max(int64(len(out.Items)), zcard-pruned)
		return out, nil
	}

	// 关键字筛选限定扫描最近活跃的有界窗口，避免大租户触发全量内存膨胀；显式非空切片确保 JSON 返回 [] 而非 null。
	matched := []SessionInfo{}
	var scanned int64
	const batchSize = int64(256)
	for offset := int64(0); scanned < maxSessionScanWindow; {
		members, err := s.rdb.ZRevRange(ctx, zsetKey, offset, offset+batchSize-1).Result()
		if err != nil {
			return out, err
		}
		if len(members) == 0 {
			break
		}
		scanned += int64(len(members))
		batchItems, batchPruned, err := s.hydrateMembers(ctx, p, 0, members, kw)
		if err != nil {
			return out, err
		}
		matched = append(matched, batchItems...)
		offset += int64(len(members)) - batchPruned
		if int64(len(members)) < batchSize {
			break
		}
	}
	start := min((page-1)*pageSize, len(matched))
	out.Items = matched[start:min(start+pageSize, len(matched))]
	out.Total = int64(len(matched))
	return out, nil
}

func (s *Service) hydrateMembers(ctx context.Context, p Principal, fixedUID uint64, members []string, kw string) ([]SessionInfo, int64, error) {
	items := []SessionInfo{}
	var pruned int64
	for batch := range slices.Chunk(members, 256) {
		type entry struct {
			owner Principal
			hash  *redis.MapStringStringCmd
		}
		entries := make([]entry, 0, len(batch))
		pipe := s.rdb.Pipeline()
		for _, member := range batch {
			owner := Principal{TenantID: p.TenantID, UserID: fixedUID, SessionID: member}
			if fixedUID == 0 {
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
			return nil, pruned, err
		}
		for _, e := range entries {
			m := e.hash.Val()
			owner := e.owner
			if len(m) == 0 {
				// 哈希自然过期后同时清理用户和租户索引。
				pruned++
				k := keys(owner)
				pipe.ZRem(ctx, k[1], owner.SessionID)
				if owner.TenantID != 0 {
					member := decimal(owner.UserID) + ":" + owner.SessionID
					pipe.SRem(ctx, k[2], member)
					pipe.ZRem(ctx, k[3], member)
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
				return nil, pruned, err
			}
		}
	}
	return items, pruned, nil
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
