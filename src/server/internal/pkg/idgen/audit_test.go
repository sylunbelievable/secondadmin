package idgen_test

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/audit"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
)

func TestAuditSinkLeaseLost(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("需要独立的 TEST_REDIS_ADDR")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()
	ids, err := idgen.NewWithRedisLease(t.Context(), rdb, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := ids.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	// 租约失效时应在访问数据库前返回错误。
	sink := audit.NewOperationLogSink(nil, ids, 1)
	if !sink.TryWrite(audit.Record{TenantID: 1}) {
		t.Fatal("入队失败")
	}
	if err := sink.Close(); !errors.Is(err, idgen.ErrLeaseLost) {
		t.Fatal(err)
	}
}
