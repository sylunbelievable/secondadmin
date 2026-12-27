package authz

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type testStore struct {
	snapshot            Snapshot
	version             int64
	loadErr, versionErr error
	loads               atomic.Int32
	gate                chan struct{}
}

func fixture() *testStore {
	return &testStore{version: 1, snapshot: Snapshot{
		Versions: map[uint64]int64{1: 1, 2: 1},
		Policies: []Policy{{1, 9, "/api/v1/users/:id", "GET"}},
		Bindings: []Binding{{1, 7, 9}, {2, 7, 9}},
	}}
}

func (s *testStore) LoadSnapshot(ctx context.Context) (Snapshot, error) {
	s.loads.Add(1)
	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return Snapshot{}, ctx.Err()
		}
	}
	return s.snapshot, s.loadErr
}
func (s *testStore) TenantPolicyVersion(context.Context, uint64) (int64, error) {
	return s.version, s.versionErr
}

func TestDomainModel(t *testing.T) {
	raw, err := os.ReadFile("../../../configs/casbin-model.conf")
	if err != nil || string(raw) != domainModel {
		t.Fatal("模型不一致", err)
	}
	if UserSubject(7) != "u:7" || RoleSubject(9) != "r:9" || TenantDomain(1) != "t:1" {
		t.Fatal("主体或域格式错误")
	}
	s := fixture()
	a := NewAuthorizer(s)
	for _, tc := range []struct {
		tenant, user uint64
		path, method string
		allow, fail  bool
	}{
		{1, 7, "/api/v1/users/42", "get", true, false},
		{2, 7, "/api/v1/users/42", "GET", false, false},
		{1, 9, "/api/v1/users/42", "GET", false, false},
		{1, 7, "/api/v1/users/42", "POST", false, false},
		{1, 7, "/api/v1/users/42/edit", "GET", false, false},
		{0, 7, "/api/v1/users/42", "GET", false, true},
		{1, 0, "/api/v1/users/42", "GET", false, true},
	} {
		ok, err := a.Enforce(t.Context(), tc.tenant, tc.user, tc.path, tc.method)
		if ok != tc.allow || (err != nil) != tc.fail {
			t.Errorf("%+v 得到 %v %v", tc, ok, err)
		}
	}
	if s.loads.Load() != 1 {
		t.Fatal("重复加载")
	}
	s.snapshot.Bindings[0].RoleID = 0
	if err := a.Reload(t.Context()); err == nil {
		t.Fatal("接受了零角色编号")
	}
}

func TestVersionCheck(t *testing.T) {
	s := fixture()
	a := NewAuthorizer(s)
	check := func(allow, fail bool) {
		t.Helper()
		ok, err := a.Enforce(t.Context(), 1, 7, "/api/v1/users/42", "GET")
		if ok != allow || (err != nil) != fail {
			t.Fatalf("放行 %v 错误 %v", ok, err)
		}
	}
	check(true, false)
	s.versionErr = errors.New("查询失败")
	check(false, true)
	s.versionErr = nil
	s.version = 2
	s.loadErr = errors.New("加载失败")
	check(false, true)
	s.loadErr = nil
	check(false, true)
	delete(s.snapshot.Versions, 1)
	check(false, true)
	s.snapshot.Versions[1] = 2
	s.snapshot.Policies = nil
	check(false, false)
	if s.loads.Load() != 5 {
		t.Fatal("每次版本落后应只加载一次")
	}
}

func TestConcurrentReload(t *testing.T) {
	a := NewAuthorizer(fixture())
	ctx := t.Context()
	if err := a.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	var wg, ready sync.WaitGroup
	ready.Add(32)
	stop := make(chan struct{})
	for range 32 {
		wg.Go(func() {
			ready.Done()
			for {
				ok, err := a.Enforce(ctx, 1, 7, "/api/v1/users/42", "GET")
				if !ok || err != nil {
					t.Errorf("并发鉴权失败 %v", err)
					return
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		})
	}
	ready.Wait()
	var writers sync.WaitGroup
	for range 4 {
		writers.Go(func() {
			for range 30 {
				if err := a.Reload(ctx); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	writers.Wait()
	close(stop)
	wg.Wait()
}

func TestBurstReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := fixture()
		s.gate = make(chan struct{})
		a := NewAuthorizer(s)
		var wg sync.WaitGroup
		for range 64 {
			wg.Go(func() {
				if err := a.Reload(t.Context()); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		close(s.gate)
		wg.Wait()
		if n := s.loads.Load(); n != 1 {
			t.Fatalf("加载次数 %d", n)
		}
	})
}

func TestReconciliation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := fixture()
		a := NewAuthorizer(s)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := a.StartSync(ctx, nil, 0); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(61 * time.Second)
		synctest.Wait()
		cancel()
		a.Wait()
		if s.loads.Load() != 2 {
			t.Fatal("默认校准间隔错误")
		}
	})
}
