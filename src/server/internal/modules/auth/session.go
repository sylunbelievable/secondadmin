package auth

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

// 会话和索引必须在同一脚本内更新。短期代理登录不能缩短其他设备的索引寿命。
var createSessionScript = redis.NewScript(`
local sid, prefix, uid = ARGV[1], ARGV[2], ARGV[3]
local limit, ttl, lifetime = tonumber(ARGV[4]), ARGV[5], tonumber(ARGV[6])
redis.call('HSET',KEYS[1],unpack(ARGV,8))
redis.call('PEXPIRE',KEYS[1],ttl)
for _,old in ipairs(redis.call('ZRANGE',KEYS[2],0,-1)) do
 if redis.call('EXISTS',prefix..old)==0 then
  redis.call('ZREM',KEYS[2],old)
  if KEYS[3] then redis.call('SREM',KEYS[3],uid..':'..old) end
  if KEYS[4] then redis.call('ZREM',KEYS[4],uid..':'..old) end
 end
end
if limit>0 then
 local count=redis.call('ZCARD',KEYS[2])
 if count>=limit then
  for _,old in ipairs(redis.call('ZRANGE',KEYS[2],0,count-limit)) do
   redis.call('DEL',prefix..old)
   redis.call('ZREM',KEYS[2],old)
   if KEYS[3] then redis.call('SREM',KEYS[3],uid..':'..old) end
   if KEYS[4] then redis.call('ZREM',KEYS[4],uid..':'..old) end
  end
 end
end
redis.call('ZADD',KEYS[2],ARGV[7],sid)
if KEYS[3] then redis.call('SADD',KEYS[3],uid..':'..sid) end
if KEYS[4] then redis.call('ZADD',KEYS[4],ARGV[7],uid..':'..sid) end
for i=2,#KEYS do
 if redis.call('TTL',KEYS[i])<=lifetime then redis.call('EXPIRE',KEYS[i],lifetime) end
end
return 1`)

// 原子比较旧摘要并轮换，重放时同时销毁会话和所有索引，禁止代理会话续期。
var rotateSessionScript = redis.NewScript(`
if redis.call('EXISTS',KEYS[1])==0 then return 0 end
if redis.call('HGET',KEYS[1],'impersonation')=='1' then return -2 end
if redis.call('HGET',KEYS[1],'refresh_hash')~=ARGV[1] then
 redis.call('DEL',KEYS[1])
 redis.call('ZREM',KEYS[2],ARGV[3])
 if KEYS[3] then redis.call('SREM',KEYS[3],ARGV[4]) end
 if KEYS[4] then redis.call('ZREM',KEYS[4],ARGV[4]) end
 return -1
end
redis.call('HSET',KEYS[1],'refresh_hash',ARGV[2],'last_seen_at',ARGV[7])
redis.call('PEXPIRE',KEYS[1],ARGV[5])
redis.call('ZADD',KEYS[2],'NX',ARGV[7],ARGV[3])
if KEYS[3] then redis.call('SADD',KEYS[3],ARGV[4]) end
if KEYS[4] then redis.call('ZADD',KEYS[4],ARGV[8],ARGV[4]) end
for i=2,#KEYS do redis.call('EXPIRE',KEYS[i],ARGV[6]) end
return 1`)

func namespace(tid uint64) (string, string) {
	if tid == 0 {
		return "auth:platform:", "admin:"
	}
	return fmt.Sprintf("auth:t:%d:", tid), "user:"
}

func keys(p Principal) []string {
	base, kind := namespace(p.TenantID)
	k := []string{base + "sess:" + p.SessionID, base + kind + decimal(p.UserID) + ":sessions"}
	if p.TenantID != 0 {
		k = append(k, base+"sessions", base+"sessions:by_seen")
	}
	return k
}

func decimal(n uint64) string { return strconv.FormatUint(n, 10) }

func seconds(t time.Duration) int64 { return int64((t + time.Second - 1) / time.Second) }

func (s *Service) indexTTL() int64 {
	return seconds(max(s.cfg.RefreshTokenTTL, s.cfg.ImpersonationTTL))
}

// clampMeta 截断并清理客户端元数据（如 deviceId、User-Agent），防止超大字符串或控制字符写入 Redis 会话哈希。
func clampMeta(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if len(s) > maxBytes {
		s = s[:maxBytes]
	}
	s = strings.ToValidUTF8(s, "")
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func (s *Service) create(ctx context.Context, p Principal, ver sessionVersions, device, refresh string) error {
	ttl := s.cfg.RefreshTokenTTL
	if p.IsImpersonation {
		ttl = s.cfg.ImpersonationTTL
	}
	base, _ := namespace(p.TenantID)
	now := time.Now()
	device = clampMeta(device, 128)
	agent := clampMeta(exchangeFrom(ctx).request.UserAgent(), 256)
	score := float64(now.UnixMicro()) / 1e6
	return createSessionScript.Run(ctx, s.rdb, keys(p), p.SessionID, base+"sess:", p.UserID, s.cfg.MaxDevices, max(1, ttl.Milliseconds()), s.indexTTL(), score,
		"user_id", p.UserID, "tenant_id", p.TenantID, "username", p.Username, "refresh_hash", digest(refresh), "pwd_ver", ver.Version, "tver", ver.TenantVersion, "uver", ver.UserVersion, "device_id", device, "impersonation", p.IsImpersonation, "actor_admin_id", p.ActorPlatformAdminID, "reason", p.ImpersonationReason, "client_ip", middleware.ClientIPFromContext(ctx), "user_agent", agent, "last_seen_at", now.Unix(), "created_at", now.Unix()).Err()
}

func (s *Service) rotate(ctx context.Context, p Principal, old, next string) error {
	now := time.Now()
	n, err := rotateSessionScript.Run(ctx, s.rdb, keys(p), digest(old), digest(next), p.SessionID, decimal(p.UserID)+":"+p.SessionID, max(1, s.cfg.RefreshTokenTTL.Milliseconds()), s.indexTTL(), now.Unix(), float64(now.UnixMicro())/1e6).Int()
	if err != nil {
		return err
	}
	switch n {
	case 1:
		return nil
	case -2:
		return apperr.Forbidden("")
	case -1:
		return apperr.Unauthorized("refresh token replay")
	default:
		return apperr.Unauthorized("")
	}
}

// 根据已验证的租户命名空间定位会话，拒绝损坏或错配的身份。
func (s *Service) session(ctx context.Context, tid uint64, sid string) (Principal, sessionVersions, error) {
	base, _ := namespace(tid)
	m, err := s.rdb.HGetAll(ctx, base+"sess:"+sid).Result()
	if err != nil {
		return Principal{}, sessionVersions{}, apperr.ServiceUnavailable("", err)
	}
	uid, e1 := strconv.ParseUint(m["user_id"], 10, 64)
	ver, e2 := strconv.ParseInt(m["pwd_ver"], 10, 64)
	actor, e3 := strconv.ParseUint(m["actor_admin_id"], 10, 64)
	tv, e4 := strconv.ParseInt(m["tver"], 10, 64)
	uv, e5 := strconv.ParseInt(m["uver"], 10, 64)
	imp := m["impersonation"] == "1"
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || uid == 0 || m["tenant_id"] != decimal(tid) || imp != (actor != 0) || imp && tid == 0 {
		return Principal{}, sessionVersions{}, apperr.Unauthorized("")
	}
	return Principal{TenantID: tid, UserID: uid, Username: m["username"], SessionID: sid, IsPlatformAdmin: tid == 0, IsImpersonation: imp, ActorPlatformAdminID: actor, ImpersonationReason: m["reason"]}, sessionVersions{ver, tv, uv}, nil
}

// 在同一脚本内校验归属并撤销，拒绝错配的租户或用户。
var revokeScript = redis.NewScript(`
if redis.call('HGET',KEYS[1],'tenant_id')~=ARGV[3] or redis.call('HGET',KEYS[1],'user_id')~=ARGV[4] then return 0 end
redis.call('DEL',KEYS[1])
redis.call('ZREM',KEYS[2],ARGV[1])
if KEYS[3] then redis.call('SREM',KEYS[3],ARGV[2]) end
if KEYS[4] then redis.call('ZREM',KEYS[4],ARGV[2]) end
return 1`)

// RevokeSession 同步撤销当前身份的单个会话。
func (s *Service) RevokeSession(ctx context.Context, p Principal) error {
	_, err := s.revokeOne(ctx, p)
	return err
}

func (s *Service) revokeOne(ctx context.Context, p Principal) (int, error) {
	return revokeScript.Run(ctx, s.rdb, keys(p), p.SessionID, decimal(p.UserID)+":"+p.SessionID, p.TenantID, p.UserID).Int()
}

var revokeUserScript = redis.NewScript(`
for _,sid in ipairs(redis.call('ZRANGE',KEYS[1],0,-1)) do
 if sid~=ARGV[3] then
  local key=ARGV[1]..sid
  if redis.call('HGET',key,'user_id')==ARGV[2] and redis.call('HGET',key,'tenant_id')==ARGV[4] then
   redis.call('DEL',key)
  end
  redis.call('ZREM',KEYS[1],sid)
  if KEYS[2] then redis.call('SREM',KEYS[2],ARGV[2]..':'..sid) end
  if KEYS[3] then redis.call('ZREM',KEYS[3],ARGV[2]..':'..sid) end
 end
end
return 1`)

func (s *Service) revokeUser(ctx context.Context, tid, uid uint64, keep string) error {
	base, _ := namespace(tid)
	return revokeUserScript.Run(ctx, s.rdb, keys(Principal{TenantID: tid, UserID: uid})[1:], base+"sess:", uid, keep, tid).Err()
}

// RevokeUserSessions 撤销指定租户下的全部用户设备。
func (s *Service) RevokeUserSessions(ctx context.Context, tid, uid uint64) error {
	if tid == 0 {
		return apperr.BadRequest("", "tenant required")
	}
	return s.revokeUser(ctx, tid, uid, "")
}

// RevokePlatformAdminSessions 仅撤销平台命名空间的管理员会话。
func (s *Service) RevokePlatformAdminSessions(ctx context.Context, uid uint64) error {
	return s.revokeUser(ctx, 0, uid, "")
}

var revokeTenantScript = redis.NewScript(`
for _,member in ipairs(redis.call('SMEMBERS',KEYS[1])) do
 local uid,sid=string.match(member,'^(%d+):(.+)$')
 redis.call('DEL',ARGV[1]..'sess:'..sid,ARGV[1]..'user:'..uid..':sessions')
end
return redis.call('DEL',KEYS[1],KEYS[2],KEYS[3])`)

// RevokeTenantSessions 按租户索引清除全部普通和代理会话。
func (s *Service) RevokeTenantSessions(ctx context.Context, tid uint64) error {
	if tid == 0 {
		return apperr.BadRequest("", "tenant required")
	}
	base, _ := namespace(tid)
	return revokeTenantScript.Run(ctx, s.rdb, []string{base + "sessions", base + "sessions:by_seen", base + "sessions:backfill_cursor"}, base).Err()
}
