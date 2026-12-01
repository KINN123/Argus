package genet

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// §7.1：401 / 403 / 404 / 5xx / 非 JSON / 自签证书 → 分别 ErrUnauthorized /
// Forbidden / NotFound / Upstream / BadResponse / TLS（errors.Is 可断言）。

func testClient(t *testing.T, srv *httptest.Server, timeout time.Duration) *Client {
	t.Helper()
	c, err := NewClient(Options{BaseURL: srv.URL, APIKey: "k", Timeout: timeout})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func TestClient_ErrorMapping(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"401", http.StatusUnauthorized, `{"error":"unauthorized"}`, ErrUnauthorized},
		{"403", http.StatusForbidden, `{"error":"policy denied"}`, ErrForbidden},
		{"404", http.StatusNotFound, `{"error":"helm release not found"}`, ErrNotFound},
		{"500", http.StatusInternalServerError, "boom", ErrUpstream},
		{"503", http.StatusBadGateway, "upstream", ErrUpstream},
		{"非 JSON（返回 HTML）", http.StatusOK, "<html>login</html>", ErrBadResponse},
		{"308 不跟随是错误形态之外的其它码", http.StatusBadGateway, "", ErrUpstream},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			cl := testClient(t, srv, 5*time.Second)
			_, err := cl.Queue(context.Background())
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v，期望 %v", err, c.want)
			}
			var se *StatusError
			if c.status >= 400 && errors.As(err, &se) && se.Status != c.status {
				t.Fatalf("StatusError.Status = %d，期望 %d", se.Status, c.status)
			}
		})
	}
}

// 自签证书（指南 §1.1：Genet 是自签证书）：不信任服务端证书 → ErrTLS 单列（红线 #2）。
func TestClient_TLSFailureIsDistinct(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c, err := NewClient(Options{BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, err = c.Queue(context.Background())
	if !errors.Is(err, ErrTLS) {
		t.Fatalf("err = %v，期望 ErrTLS", err)
	}
	// 用服务端证书作为 CA 后应该能通。
	c2, err := NewClient(Options{BaseURL: srv.URL, APIKey: "k", CAFile: writeTempCA(t, srv)})
	if err != nil {
		t.Fatalf("NewClient(CA): %v", err)
	}
	if _, err = c2.Queue(context.Background()); err != nil {
		t.Fatalf("带 CA 后仍失败: %v", err)
	}
}

// 超时 → ErrTimeout（快照层归 unreachable）。
func TestClient_Timeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
	}))
	defer srv.Close()
	cl := testClient(t, srv, 50*time.Millisecond)
	start := time.Now()
	_, err := cl.Queue(context.Background())
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v，期望 ErrTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("超时未生效（%v）", elapsed)
	}
}

// Queue 正常路径：enabled=false（平台未启用）、queue=null（队列尚未创建）、
// 池空时 capability/physicalCapacity/overused 被省略（红线 #3）。
func TestClient_QueueParsing(t *testing.T) {
	body := `{
	  "enabled": false, "schedulerName": "volcano", "poolType": "exclusive",
	  "queueName": "genet-exclusive", "queue": null
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	cl := testClient(t, srv, 5*time.Second)
	q, err := cl.Queue(context.Background())
	if err != nil {
		t.Fatalf("Queue: %v", err)
	}
	if q.Enabled == nil || *q.Enabled {
		t.Fatalf("enabled 应为 false（显式给了）: %v", q.Enabled)
	}
	if q.Queue != nil {
		t.Fatalf("queue 应为 null（尚未创建 ≠ 空闲）")
	}
	// enabled 缺省（omitempty）≠ false。
	q2, err := queueFromBody(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if q2.Enabled != nil {
		t.Fatalf("缺字段时 Enabled 应为 nil，得到 %v", *q2.Enabled)
	}
	if q2.Queue != nil && q2.Queue.Overused != nil {
		t.Fatal("缺字段时 Overused 应为 nil（缺字段 ≠ false，红线 #3）")
	}
}

// queueFromBody 用给定响应体跑一次 Queue（字段缺省语义测试用）。
func queueFromBody(t *testing.T, body string) (*QueueResponse, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	return testClient(t, srv, 5*time.Second).Queue(context.Background())
}

// writeTempCA 把 httptest TLS 服务端证书写成 PEM 文件（自签 CA 路径测试用）。
func writeTempCA(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	cert := srv.Certificate()
	if cert == nil {
		t.Fatal("服务端没有证书")
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatalf("写 CA 文件: %v", err)
	}
	return path
}

// 鉴权头与 Accept 头必须带上（指南 §1.2 鉴权）。
func TestClient_SendsAuthHeaders(t *testing.T) {
	var gotAuth, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotAccept = r.Header.Get("Authorization"), r.Header.Get("Accept")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	cl := testClient(t, srv, 5*time.Second)
	_, _ = cl.Queue(context.Background())
	if gotAuth != "Bearer k" || gotAccept != "application/json" {
		t.Fatalf("Authorization=%q Accept=%q", gotAuth, gotAccept)
	}
}

// Releases 逐项容错：单项解析失败跳过，不让整体失败（指南 §3.1）。
func TestClient_ReleasesPerItemTolerance(t *testing.T) {
	body := `{"items":[
	  {"name":"rel-ok","status":"deployed","callInfo":{"endpoint":{"status":"ready","url":"http://x"},"model":"m1"}},
	  "not-an-object",
	  {"name":"rel-ok2","status":"failed"},
	  {"name":123}
	]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	cl := testClient(t, srv, 5*time.Second)
	rels, err := cl.Releases(context.Background())
	if err != nil {
		t.Fatalf("Releases: %v", err)
	}
	if len(rels) != 2 {
		t.Fatalf("items = %d，期望 2（坏项跳过）", len(rels))
	}
	if rels[0].Name != "rel-ok" || rels[0].CallInfo.Endpoint.URL != "http://x" || rels[0].CallInfo.Model != "m1" {
		t.Fatalf("首项字段错误: %+v", rels[0])
	}
	if rels[1].Status != "failed" {
		t.Fatalf("第二项 status = %q", rels[1].Status)
	}
}

// FailedOperationMessage：release 没建出来时的唯一失败原因（helm 原文，§2.10）。
func TestClient_FailedOperationMessage(t *testing.T) {
	body := `{"items":[{"name":"rel","status":"failed","message":""},
	                  {"name":"rel","status":"failed","message":"Error: failed to render chart: no such file"}],
	          "total":2,"page":1,"pageSize":5}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.RawQuery, "status=failed") || !strings.Contains(r.URL.RawQuery, "workloadName=rel") {
			t.Errorf("查询参数缺失: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	cl := testClient(t, srv, 5*time.Second)
	msg, err := cl.FailedOperationMessage(context.Background(), "rel")
	if err != nil {
		t.Fatalf("FailedOperationMessage: %v", err)
	}
	if msg != "Error: failed to render chart: no such file" {
		t.Fatalf("message = %q", msg)
	}
	// 全空 → 空串 + nil（"取不到就算了"，Jenkins 口径）。
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"message":""}],"total":1}`))
	}))
	defer empty.Close()
	cl2 := testClient(t, empty, 5*time.Second)
	msg, err = cl2.FailedOperationMessage(context.Background(), "rel")
	if err != nil || msg != "" {
		t.Fatalf("msg=%q err=%v，期望空串+nil", msg, err)
	}
}

// PodGroup Reason()：从后往前找第一个非空 message，回退 reason（§3.1）。
func TestPodGroupReason(t *testing.T) {
	pg := PodGroupSummary{Conditions: []Condition{
		{Reason: "r0", Message: "m0"},
		{Reason: "r1", Message: ""},
	}}
	if got := pg.Reason(); got != "m0" {
		t.Fatalf("Reason = %q，期望 m0（逆序第一个非空 message）", got)
	}
	pg2 := PodGroupSummary{Conditions: []Condition{{Reason: "Gated"}}}
	if got := pg2.Reason(); got != "Gated" {
		t.Fatalf("Reason = %q，期望回退 reason", got)
	}
	pg3 := PodGroupSummary{} // conditions 为空 → ""，不阻塞（§7.1）
	if got := pg3.Reason(); got != "" {
		t.Fatalf("Reason = %q，期望空", got)
	}
	var nilPG *PodGroupSummary
	if nilPG.Reason() != "" {
		t.Fatal("nil 接收者不应 panic")
	}
}
