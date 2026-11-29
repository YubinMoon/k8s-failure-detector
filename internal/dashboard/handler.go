package dashboard

import (
	"bytes"
	_ "embed"
	"html/template"
	"log/slog"
	"net/http"
	"time"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

//go:embed page.html
var pageHTML string

// pageTemplate는 화면 템플릿이다. embed로 바이너리에 넣어 파일을 따로 배포하지 않는다.
// html/template은 이름·근거 문장에 든 HTML 특수문자를 글자로 바꿔 적는다.
var pageTemplate = template.Must(template.New("page").Parse(pageHTML))

// Server는 브라우저 요청을 받아 화면을 만드는 HTTP 처리기다.
type Server struct {
	cfg       config.DashboardConfig
	collector detpb.CollectorClient
	detector  detpb.DetectorClient
	now       func() time.Time
	cache     stateCache // 마지막으로 받은 판정 결과. 여러 요청이 함께 쓰므로 잠금이 있다
}

// NewServer는 처리기를 만든다. now가 nil이면 time.Now를 쓴다.
func NewServer(cfg config.DashboardConfig, collector detpb.CollectorClient, detector detpb.DetectorClient, now func() time.Time) *Server {
	if now == nil {
		now = time.Now
	}
	return &Server{cfg: cfg, collector: collector, detector: detector, now: now}
}

// Handler는 주소별 처리기를 돌려준다. 등록하지 않은 주소는 404, GET이 아닌 요청은 405다.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.page)
	mux.HandleFunc("GET /healthz", s.healthz)
	return mux
}

// healthz는 프로세스가 응답하면 200이다. Collector·Detection Engine의 상태와 관계없다.
// 두 곳이 멈춰도 화면은 떠서 그 사실을 보여 줘야 하기 때문이다.
func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

// page는 화면 요청을 처리한다. 두 조회는 차례로 하고, 한쪽이 실패해도 다른 쪽 결과로 화면을 만든다.
func (s *Server) page(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	q := r.URL.Query()
	in := pageInput{
		Now: now, Range: parseRange(q.Get("range")), Refresh: q.Get("refresh") != "off",
		RefreshSec: int(s.cfg.RefreshInterval / time.Second), StaleAfter: s.cfg.StateStaleAfter, Focus: q.Get("focus"),
	}

	// 1) 판정 결과. 실패하면 마지막으로 받은 결과를 쓴다.
	st, err := fetchState(r.Context(), s.detector, s.cfg.QueryTimeout)
	if err != nil {
		slog.Warn("detector query failed", "err", err)
	}
	in.State, in.StateErr = s.cache.keep(st, err), err

	// 2) 메트릭. 판정 결과가 없으면 메트릭을 붙일 서비스·노드 목록이 없으므로 조회하지 않는다.
	if in.State != nil {
		in.Metrics, in.MetricsErr = fetchMetrics(r.Context(), s.collector, now.Add(-in.Range.Dur), now, s.cfg.QueryTimeout)
		if in.MetricsErr != nil {
			slog.Warn("collector query failed", "err", in.MetricsErr)
		}
	}

	// 3) 화면을 버퍼에 먼저 만든다. 템플릿 처리 중 오류가 나면 반쯤 쓴 화면 대신 500을 돌려준다.
	var buf bytes.Buffer
	if err := pageTemplate.Execute(&buf, buildPage(in)); err != nil {
		slog.Error("render failed", "err", err)
		http.Error(w, "화면을 만들지 못했습니다", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}
