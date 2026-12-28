package auth

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
)

// TestBackfillLegacyTenantSessions5000 验证 5000 个旧 SET 存量会话在不重新登录或刷新时，
// 通过持久化游标在数次有界列表查询后完整收敛到 sessions:by_seen 索引并清理游标。
func TestBackfillLegacyTenantSessions5000(t *testing.T) {
	addr := os.Getenv("AUTH_TEST_REDIS")
	if addr == "" {
		addr = os.Getenv("TEST_REDIS_ADDR")
	}
	if addr == "" {
		t.Skip("需要 AUTH_TEST_REDIS 或 TEST_REDIS_ADDR")
	}
	ctx := t.Context()
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()

	const tid = uint64(987654321)
	const total = 5000
	base, _ := namespace(tid)
	setKey := base + "sessions"
	zsetKey := base + "sessions:by_seen"
	cursorKey := setKey + ":backfill_cursor"

	cleanup := func() {
		pipe := rdb.Pipeline()
		for i := 1; i <= total; i++ {
			pipe.Del(ctx, fmt.Sprintf("%ssess:legacy-%d", base, i))
		}
		pipe.Del(ctx, setKey, zsetKey, cursorKey)
		_, _ = pipe.Exec(ctx)
	}
	cleanup()
	defer cleanup()

	now := time.Now().Unix()
	for start := 1; start <= total; start += 500 {
		pipe := rdb.Pipeline()
		end := min(start+499, total)
		for i := start; i <= end; i++ {
			sid := fmt.Sprintf("legacy-%d", i)
			member := fmt.Sprintf("%d:%s", i, sid)
			pipe.SAdd(ctx, setKey, member)
			pipe.HSet(ctx, base+"sess:"+sid,
				"tenant_id", tid,
				"user_id", i,
				"username", fmt.Sprintf("u%d", i),
				"created_at", now-int64(i),
				"last_seen_at", now-int64(i),
			)
			pipe.Expire(ctx, base+"sess:"+sid, 5*time.Minute)
		}
		if _, err := pipe.Exec(ctx); err != nil {
			t.Fatalf("写入存量会话失败: %v", err)
		}
	}

	svc := NewService(config.Auth{
		JWTSecret:        "0123456789abcdef0123456789abcdef",
		AccessTokenTTL:   time.Minute,
		RefreshTokenTTL:  time.Hour,
		ImpersonationTTL: time.Minute,
		MaxDevices:       5,
	}, nil, rdb, nil)

	adminCtx := WithPrincipal(ctx, Principal{TenantID: tid, UserID: 1, SessionID: "legacy-1"})
	var prev int64
	for attempt := 1; attempt <= 6; attempt++ {
		page, err := svc.listSessions(adminCtx, sessionQuery{})
		if err != nil {
			t.Fatalf("第 %d 次查询失败: %v", attempt, err)
		}
		if len(page.Items) == 0 {
			t.Fatalf("第 %d 次查询未返回任何会话", attempt)
		}
		got := rdb.ZCard(ctx, zsetKey).Val()
		if got < prev {
			t.Fatalf("索引数量回退: prev=%d got=%d", prev, got)
		}
		prev = got
		if got == total {
			break
		}
	}
	if got := rdb.ZCard(ctx, zsetKey).Val(); got != total {
		t.Fatalf("5000 个存量会话未完整收敛: zcard=%d", got)
	}
	if rdb.Exists(ctx, cursorKey).Val() != 0 {
		t.Fatal("完整收敛后未清理回填游标")
	}
	// 完整收敛后最后一名（page=250, pageSize=20）应可直接分页命中。
	lastPage, err := svc.listSessions(adminCtx, sessionQuery{})
	if err != nil || lastPage.Total != total {
		t.Fatalf("完整收敛后总数异常: total=%d err=%v", lastPage.Total, err)
	}
}
