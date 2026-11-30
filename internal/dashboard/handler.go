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

//go:embed topology.html
var topologyHTML string

// pageTemplate는 화면 템플릿이다. embed로 바이너리에 넣어 파일을 따로 배포하지 않는다.
// html/template은 이름·근거 문장에 든 HTML 특수문자를 글자로 바꿔 적는다.
var pageTemplate = template.Must(template.New("page").Parse(pageHTML))

// topologyTemplate은 서비스 토폴로지 템플릿이다. 기존 화면 템플릿과 따로 두어 서로 영향을 주지 않는다.
var topologyTemplate = template.Must(template.New("topology").Parse(topologyHTML))

// Server는 브라우저 요청을 받아 화면을 만드는 HTTP 처리기다.
type Server struct {
	cfg       config.DashboardConfig
	collector detpb.CollectorClient
	topology  detpb.TopologyClient // Collector의 연결 조회(서비스 토폴로지). Collector와 같은 gRPC 연결을 쓴다
	detector  detpb.DetectorClient
	now       func() time.Time
	cache     stateCache // 마지막으로 받은 판정 결과. 여러 요청이 함께 쓰므로 잠금이 있다
}

// NewServer는 처리기를 만든다. now가 nil이면 time.Now를 쓴다.
func NewServer(cfg config.DashboardConfig, collector detpb.CollectorClient, topology detpb.TopologyClient, detector detpb.DetectorClient, now func() time.Time) *Server {
	if now == nil {
		now = time.Now
	}
	return &Server{cfg: cfg, collector: collector, topology: topology, detector: detector, now: now}
}

// Handler는 주소별 처리기를 돌려준다. 등록하지 않은 주소는 404, GET이 아닌 요청은 405다.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.page)
	mux.HandleFunc("GET /topology", s.topologyPage)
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

	// 3) 화면을 만든다.
	render(w, pageTemplate, buildPage(in))
}

// topologyPage는 서비스 토폴로지 요청을 처리한다. 두 조회는 차례로 하고, 한쪽이 실패해도 다른 쪽 결과로 화면을 만든다.
func (s *Server) topologyPage(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	q := r.URL.Query()
	in := topoInput{
		Now: now, Range: parseTopoRange(q.Get("range")), Namespace: s.cfg.TopologyNamespace,
		Refresh: q.Get("refresh") != "off", RefreshSec: int(s.cfg.RefreshInterval / time.Second),
		Rule: edgeRule{RTTMs: s.cfg.EdgeRTTMs, Consecutive: s.cfg.EdgeConsecutive, StaleAfter: s.cfg.EdgeStaleAfter},
	}
	// 주소에 ns가 있으면 빈 값(전체)이어도 그 값을 쓰고, 없으면 기본 namespace(TOPOLOGY_NAMESPACE)를 쓴다.
	if q.Has("ns") {
		in.Namespace = q.Get("ns")
	}

	// 1) 판정 결과(상태 색과 Pod 목록). 실패하면 기존 화면과 같이 마지막으로 받은 결과를 쓴다.
	st, err := fetchState(r.Context(), s.detector, s.cfg.QueryTimeout)
	if err != nil {
		slog.Warn("detector query failed", "err", err)
	}
	in.State, in.StateErr = s.cache.keep(st, err), err

	// 2) 연결. 판정 결과가 없어도 조회한다(연결만으로 칸과 선을 그릴 수 있다).
	in.Conns, in.ConnsErr = fetchConnections(r.Context(), s.topology, now.Add(-in.Range.Dur), now, s.cfg.QueryTimeout)
	if in.ConnsErr != nil {
		slog.Warn("connection query failed", "err", in.ConnsErr)
	}

	// 3) 화면을 만든다.
	render(w, topologyTemplate, buildTopology(in))
}

// render는 화면을 버퍼에 먼저 만든다. 템플릿 처리 중 오류가 나면 반쯤 쓴 화면 대신 500을 돌려준다.
func render(w http.ResponseWriter, t *template.Template, data any) {
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		slog.Error("render failed", "err", err)
		http.Error(w, "화면을 만들지 못했습니다", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}
