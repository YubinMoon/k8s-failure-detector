package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func get(t *testing.T, h http.Handler, method, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	body, _ := io.ReadAll(rec.Body)
	return rec.Code, string(body)
}

func sources(t *testing.T, h http.Handler) map[string]map[string]any {
	t.Helper()
	code, body := get(t, h, http.MethodGet, "/debug/sources")
	if code != http.StatusOK {
		t.Fatalf("/debug/sources = %d", code)
	}
	var got map[string]map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("JSON 아님: %v: %s", err, body)
	}
	return got
}

func isRFC3339(v any) bool {
	s, _ := v.(string)
	_, err := time.Parse(time.RFC3339, s)
	return err == nil
}

func TestHTTP(t *testing.T) {
	s := NewSources("procfs", "cgroup")
	srv := NewHTTP(":0", s)
	h := srv.Handler
	if srv.ReadHeaderTimeout != 5*time.Second {
		t.Errorf("ReadHeaderTimeout = %v", srv.ReadHeaderTimeout)
	}

	if code, body := get(t, h, http.MethodGet, "/healthz"); code != http.StatusOK || body != "ok" {
		t.Errorf("/healthz = %d %q", code, body)
	}
	if code, _ := get(t, h, http.MethodGet, "/other"); code != http.StatusNotFound {
		t.Errorf("/other = %d, want 404", code)
	}
	if code, _ := get(t, h, http.MethodPost, "/healthz"); code != http.StatusMethodNotAllowed {
		t.Errorf("POST /healthz = %d, want 405", code)
	}

	// 처음에는 등록한 출처가 모두 ok=false이고 시각·오류가 비어 있다.
	got := sources(t, h)
	if len(got) != 2 {
		t.Fatalf("출처 %d개, want 2: %v", len(got), got)
	}
	for name, src := range got {
		if src["ok"] != false || src["last_success"] != "" || src["last_error"] != "" || src["last_error_at"] != "" {
			t.Errorf("%s 초기값 = %v", name, src)
		}
	}

	s.Report("procfs", nil)
	s.Report("cgroup", errors.New("boom"))
	got = sources(t, h)
	if p := got["procfs"]; p["ok"] != true || !isRFC3339(p["last_success"]) || p["last_error"] != "" {
		t.Errorf("procfs = %v", p)
	}
	if c := got["cgroup"]; c["ok"] != false || c["last_error"] != "boom" || !isRFC3339(c["last_error_at"]) || c["last_success"] != "" {
		t.Errorf("cgroup = %v", c)
	}

	// 성공 뒤 실패: 마지막 성공 시각은 남고, 다시 성공해도 마지막 오류는 남는다.
	s.Report("procfs", errors.New("gone"))
	if p := sources(t, h)["procfs"]; p["ok"] != false || !isRFC3339(p["last_success"]) || p["last_error"] != "gone" {
		t.Errorf("procfs 실패 후 = %v", p)
	}
	s.Report("procfs", nil)
	if p := sources(t, h)["procfs"]; p["ok"] != true || p["last_error"] != "gone" {
		t.Errorf("procfs 복구 후 = %v", p)
	}
}

func TestGRPCHealth(t *testing.T) {
	gs, hs := NewGRPC()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	check := func(want healthpb.HealthCheckResponse_ServingStatus) {
		t.Helper()
		resp, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
		if err != nil || resp.GetStatus() != want {
			t.Errorf("Check = %v, %v, want %v", resp.GetStatus(), err, want)
		}
	}
	check(healthpb.HealthCheckResponse_SERVING)
	hs.SetServingStatus("", healthpb.HealthCheckResponse_NOT_SERVING)
	check(healthpb.HealthCheckResponse_NOT_SERVING)

	if n := len(gs.GetServiceInfo()); n != 1 {
		t.Errorf("등록된 gRPC 서비스 %d개, want 1(health)", n)
	}
}
