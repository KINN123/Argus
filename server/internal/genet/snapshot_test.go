package genet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// snapshot.go 的行为要求（§3.1）：TTL 缓存 + 单飞 + 失败退避；失败时 Available=false、
// 数据置空、曾成功过则 Stale=true；绝不回放上一轮数字。

func snapshotServer(t *testing.T, hits *atomic.Int64, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(body))
	}))
}

const okQueueBody = `{"enabled":true,"queue":{"name":"genet-exclusive","state":"Open","running":1}}`

func TestSnapshot_Disabled(t *testing.T) {
	s := NewSnapshooter(nil, SnapshotOptions{Enabled: false})
	snap := s.Snapshot(context.Background())
	if snap.Genet.Available || derefDetail(snap.Genet.Detail) != DetailDisabled {
		t.Fatalf("期望 disabled 降级: %+v", snap.Genet)
	}
	if snap.Queue != nil || snap.PodGroups != nil || snap.Releases != nil {
		t.Fatalf("降级时数据必须为空: %+v", snap)
	}
}

func TestSnapshot_SuccessAndTTL(t *testing.T) {
	var hits atomic.Int64
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	srv := snapshotServer(t, &hits, okQueueBody)
	defer srv.Close()
	cl := testClient(t, srv, 5*time.Second)
	s := NewSnapshooter(cl, SnapshotOptions{Enabled: true, TTL: 20 * time.Second, Now: func() time.Time { return now }})

	snap := s.Snapshot(context.Background())
	if !snap.Genet.Available {
		t.Fatalf("期望可用: %+v", snap.Genet)
	}
	if snap.Queue == nil || snap.Queue.Queue == nil || snap.Queue.Queue.Name != "genet-exclusive" {
		t.Fatalf("queue 解析错误: %+v", snap.Queue)
	}
	first := hits.Load()

	// TTL 内命中缓存。
	now = now.Add(5 * time.Second)
	_ = s.Snapshot(context.Background())
	if hits.Load() != first {
		t.Fatalf("TTL 内不应重打 API（hits=%d）", hits.Load())
	}
	// TTL 过期重刷。
	now = now.Add(30 * time.Second)
	_ = s.Snapshot(context.Background())
	if hits.Load() == first {
		t.Fatal("TTL 过期后应重刷")
	}
}

func TestSnapshot_FailureClearsDataAndNeverReplays(t *testing.T) {
	var hits atomic.Int64
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	srv := snapshotServer(t, &hits, okQueueBody)
	defer srv.Close()
	cl := testClient(t, srv, 5*time.Second)
	ttl := 20 * time.Second
	s := NewSnapshooter(cl, SnapshotOptions{Enabled: true, TTL: ttl, Backoff: time.Hour, Now: func() time.Time { return now }})

	if snap := s.Snapshot(context.Background()); !snap.Genet.Available {
		t.Fatalf("首次应成功: %+v", snap.Genet)
	}
	now = now.Add(30 * time.Second) // TTL 过期

	// 服务端开始 500：快照必须降级，数字清空、Stale=true（曾成功过）。
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	snap := s.Snapshot(context.Background())
	if snap.Genet.Available {
		t.Fatal("上游 500 后不应可用")
	}
	if got := derefDetail(snap.Genet.Detail); got != DetailUnreachable {
		t.Fatalf("detail = %q，期望 unreachable（5xx 归不可达）", got)
	}
	if !snap.Genet.Stale {
		t.Fatal("曾成功过 → Stale=true")
	}
	if snap.Queue != nil || len(snap.Releases) != 0 {
		t.Fatalf("降级时不得回放上一轮数字（红线 #1）: queue=%v releases=%d", snap.Queue, len(snap.Releases))
	}

	// 退避窗口内：不再打 API（hits 不增长）。
	failed := hits.Load()
	now = now.Add(5 * time.Second)
	_ = s.Snapshot(context.Background())
	if hits.Load() != failed {
		t.Fatal("退避窗口内不应重试")
	}
}

func TestSnapshot_AuthAndSchemaDetails(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"401→auth_failed", http.StatusUnauthorized, `{"error":"x"}`, DetailAuthFailed},
		{"403→auth_failed", http.StatusForbidden, `{"error":"x"}`, DetailAuthFailed},
		{"HTML→schema_error", http.StatusOK, "<html>oops</html>", DetailSchemaError},
		{"网络错误→unreachable", 200, "", DetailUnreachable}, // 由 closed server 触发
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var (
				srv *httptest.Server
				cl  *Client
			)
			switch c.name {
			case "网络错误→unreachable":
				// 指向一个必然不存在的端口（连接拒绝 → ErrNetwork → unreachable）。
				cl, _ = NewClient(Options{BaseURL: "http://127.0.0.1:1", APIKey: "k", Timeout: 2 * time.Second})
			default:
				var err error
				srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(c.status)
					_, _ = w.Write([]byte(c.body))
				}))
				defer srv.Close()
				cl, err = NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
				if err != nil {
					t.Fatal(err)
				}
			}
			s := NewSnapshooter(cl, SnapshotOptions{Enabled: true})
			snap := s.Snapshot(context.Background())
			if snap.Genet.Available {
				t.Fatal("不应可用")
			}
			if got := derefDetail(snap.Genet.Detail); got != c.want {
				t.Fatalf("detail = %q，期望 %q", got, c.want)
			}
		})
	}
}

// 单飞：并发 20 个请求只打一轮 API。
func TestSnapshot_SingleFlight(t *testing.T) {
	var hits atomic.Int64
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		<-release // 挡住第一轮刷新，让并发请求都进入等待分支
		_, _ = w.Write([]byte(okQueueBody))
	}))
	defer srv.Close()
	cl := testClient(t, srv, 10*time.Second)
	s := NewSnapshooter(cl, SnapshotOptions{Enabled: true, TTL: time.Minute})

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.Snapshot(context.Background())
		}()
	}
	time.Sleep(100 * time.Millisecond) // 让 goroutine 都到位
	close(release)
	wg.Wait()
	if n := hits.Load(); n != 3 { // queue/podgroups/releases 各一次
		t.Fatalf("hits = %d，期望 3（单飞）", n)
	}
}
