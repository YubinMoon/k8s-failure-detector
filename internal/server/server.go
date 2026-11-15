// Package server는 Agent의 HTTP(상태 확인·진단) 서버와 gRPC health 서버를 만든다.
package server

import (
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

type source struct {
	OK          bool   `json:"ok"`
	LastSuccess string `json:"last_success"`
	LastError   string `json:"last_error"`
	LastErrorAt string `json:"last_error_at"`
}

// Sources는 수집 출처별 마지막 읽기 결과다. 고루틴 안전.
type Sources struct {
	mu sync.Mutex
	m  map[string]source
}

// NewSources는 names를 모두 ok=false로 등록한다.
func NewSources(names ...string) *Sources {
	s := &Sources{m: map[string]source{}}
	for _, n := range names {
		s.m[n] = source{}
	}
	return s
}

// Report는 name 출처의 읽기 결과를 기록한다. err == nil이면 성공.
func (s *Sources) Report(name string, err error) {
	now := time.Now().UTC().Format(time.RFC3339)
	s.mu.Lock()
	defer s.mu.Unlock()
	src := s.m[name]
	if src.OK = err == nil; src.OK {
		src.LastSuccess = now
	} else {
		src.LastError, src.LastErrorAt = err.Error(), now
	}
	s.m[name] = src
}

// NewHTTP는 GET /healthz, GET /debug/sources만 받는 서버를 만든다.
func NewHTTP(addr string, s *Sources) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /debug/sources", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		body, err := json.Marshal(s.m)
		s.mu.Unlock()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	return &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
}

// NewGRPC는 grpc.health.v1만 등록한 서버를 만든다. 서비스 ""는 SERVING으로 시작한다.
func NewGRPC() (*grpc.Server, *health.Server) {
	gs, hs := grpc.NewServer(), health.NewServer()
	healthpb.RegisterHealthServer(gs, hs)
	return gs, hs
}
