package dashboard

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/YubinMoon/k8s-failure-detector/internal/config"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// testServer는 at(60)을 현재 시각으로 쓰는 처리기를 만든다(자동 갱신 5초, 제한 시간 2초).
func testServer(col *fakeCollector, det *fakeDetector) *Server {
	return newTestServer(col, &fakeTopology{}, det)
}

// topoServer는 서비스 토폴로지 시험용 처리기다. 기본 namespace는 shop이다.
func topoServer(topo *fakeTopology, det *fakeDetector) *Server {
	return newTestServer(&fakeCollector{}, topo, det)
}

func newTestServer(col *fakeCollector, topo *fakeTopology, det *fakeDetector) *Server {
	cfg := config.DashboardConfig{
		RefreshInterval: 5 * time.Second, QueryTimeout: 2 * time.Second, StateStaleAfter: 15 * time.Second,
		EdgeRTTMs: 100, EdgeConsecutive: 3, EdgeStaleAfter: 20 * time.Second, TopologyNamespace: "shop",
	}
	return NewServer(cfg, col, topo, det, func() time.Time { return at(60) })
}

// get은 처리기에 요청을 보내고 상태 코드와 본문을 돌려준다.
func get(t *testing.T, s *Server, method, url string) (int, string, http.Header) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(method, url, nil))
	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		t.Fatal(err)
	}
	return rec.Code, string(body), rec.Result().Header
}

func contains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("본문에 %q가 없다", w)
		}
	}
}

func TestPageRequest(t *testing.T) {
	limit := f64(200)
	var r rows
	// 이어진 두 구간에 점이 있어야 선(polyline)이 된다.
	r.pod("node-b", 45, "cart-2", "cart", ok, f64(6), ctrIn{cpu: f64(100), limit: limit, memMiB: u64(50)})
	r.pod("node-b", 55, "cart-2", "cart", ok, f64(8), ctrIn{cpu: f64(180), limit: limit, memMiB: u64(50)})
	col := &fakeCollector{resp: &r.resp}
	s := testServer(col, &fakeDetector{state: testState()})

	code, body, header := get(t, s, http.MethodGet, "/?range=1m")
	if code != http.StatusOK || !strings.HasPrefix(header.Get("Content-Type"), "text/html") {
		t.Fatalf("응답 = %d %s", code, header.Get("Content-Type"))
	}
	contains(t, body,
		`<meta http-equiv="refresh" content="5">`,
		`href="/?range=1m" class="active"`, "자동 갱신 끄기", "주의",
		"cart", "WARN", "8.0 ms", "90%", "node-b", "UNREACHABLE", "HB 30초",
		"응답 지연", "메모리", "<polyline", `data-svc="shop/cart"`, `data-tip="cart · WARN`,
		`href="/topology"`, "서비스 토폴로지", // 위쪽의 서비스 토폴로지 링크
		`class="inc-body" data-keep-scroll="incidents"`) // 자동 갱신 뒤에도 장애 목록 스크롤 위치를 되살린다
	// 1분 범위는 한 번에 조회한다.
	if len(col.reqs) != 1 || !col.reqs[0].GetFrom().AsTime().Equal(at(0)) || !col.reqs[0].GetTo().AsTime().Equal(at(60)) {
		t.Errorf("Collector 조회 = %v", col.reqs)
	}
}

// 자동 갱신은 페이지 전체를 다시 받으므로, 펼친 최근 복구 장애를 되살리려면 카드마다 갱신 뒤에도 같은 장애 ID가 있고
// 스크립트가 그 ID를 기억했다가 다시 펼쳐야 한다. 스크립트의 실제 동작은 브라우저에서 확인한다.
func TestPageRequestKeepOpen(t *testing.T) {
	st := testState()
	st.Incidents = []*detpb.Incident{
		firing(9, detpb.Severity_SEVERITY_CRITICAL, "node:node-b", 20, 45),
		{Id: 7, State: detpb.IncidentState_INCIDENT_STATE_RESOLVED, Severity: detpb.Severity_SEVERITY_WARNING, Title: "front 응답 지연",
			StartedAt: tsAt(0), DetectedAt: tsAt(10), RecoveredAt: tsAt(40)},
	}
	_, body, _ := get(t, testServer(&fakeCollector{}, &fakeDetector{state: st}), http.MethodGet, "/")
	contains(t, body,
		`<details class="res s-warn" data-keep-open="7"`,
		`querySelectorAll("details[data-keep-open][open]")`, // 떠나기 직전: 펼친 장애 ID를 적는다
		`d.open = true`) // 다시 열 때: 같은 ID를 펼친다
	// 진행 중 카드는 늘 펼쳐져 있으므로 기억할 것이 없다.
	if n := strings.Count(body, `data-keep-open="`); n != 1 {
		t.Errorf("data-keep-open 속성 %d개, 기대 1개", n)
	}
	// 펼친 뒤에야 목록 높이가 정해지므로, 펼침을 스크롤 위치보다 먼저 되살린다.
	open, scroll := strings.Index(body, "d.open = true"), strings.Index(body, "p.scrollTop = v[1]")
	if open < 0 || scroll < 0 || open > scroll {
		t.Errorf("펼침(%d)을 스크롤 위치(%d)보다 먼저 되살려야 한다", open, scroll)
	}
}

// focus 값으로 범례에서 고른 서비스를 고정한다. 판정 결과에 없는 서비스면 고정하지 않는다.
func TestPageRequestFocus(t *testing.T) {
	s := testServer(&fakeCollector{}, &fakeDetector{state: testState()})
	_, body, _ := get(t, s, http.MethodGet, "/?range=1m&focus=shop%2Fcart")
	contains(t, body, `data-pin="shop/cart"`, `href="/?focus=shop%2Fcart&amp;range=5m"`)
	_, body, _ = get(t, s, http.MethodGet, "/?focus=shop%2Fnone")
	contains(t, body, `data-pin=""`)
}

func TestPageRequestOptions(t *testing.T) {
	col := &fakeCollector{}
	s := testServer(col, &fakeDetector{state: testState()})

	_, body, _ := get(t, s, http.MethodGet, "/?range=5m&refresh=off")
	if strings.Contains(body, "http-equiv") {
		t.Error("refresh=off인데 자동 갱신 태그가 있다")
	}
	contains(t, body, "자동 갱신 켜기", `href="/?range=5m&amp;refresh=off" class="active"`)

	// 목록에 없는 범위는 15분이고, 1분씩 15번 조회한다.
	col.reqs = nil
	get(t, s, http.MethodGet, "/?range=2h")
	if len(col.reqs) != 15 {
		t.Errorf("조회 %d번, 기대 15번", len(col.reqs))
	}
}

func TestPageRequestFailures(t *testing.T) {
	// 판정 결과를 받은 적이 없으면 메트릭을 조회하지 않고 "판정 정보 없음"만 보여 준다.
	col := &fakeCollector{}
	det := &fakeDetector{err: errors.New("connection refused")}
	s := testServer(col, det)
	code, body, _ := get(t, s, http.MethodGet, "/")
	if code != http.StatusOK || len(col.reqs) != 0 {
		t.Errorf("응답 %d, Collector 조회 %d번", code, len(col.reqs))
	}
	contains(t, body, "판정 정보를 가져오지 못함: get state: connection refused", "판정 정보 없음")

	// 한 번 받은 뒤 실패하면 마지막 결과를 흐리게 보여 준다.
	det.state, det.err = testState(), nil
	get(t, s, http.MethodGet, "/")
	det.state, det.err = nil, errors.New("deadline exceeded")
	_, body, _ = get(t, s, http.MethodGet, "/")
	contains(t, body, "흐리게", "main dim", "cart")

	// 메트릭 조회가 실패해도 상태는 보여 준다.
	s = testServer(&fakeCollector{failAt: 1}, &fakeDetector{state: testState()})
	_, body, _ = get(t, s, http.MethodGet, "/")
	contains(t, body, "메트릭을 가져오지 못함", "WARN", "관측 불가", `class="gap"`)
}

// 이름과 근거에 든 HTML 특수문자는 글자로 바꿔 적는다(html/template).
func TestPageEscapesText(t *testing.T) {
	st := testState()
	st.Services[0].Name = "<script>alert(1)</script>"
	_, body, _ := get(t, testServer(&fakeCollector{}, &fakeDetector{state: st}), http.MethodGet, "/")
	if strings.Contains(body, "<script>alert(1)") {
		t.Error("특수문자를 바꾸지 않았다")
	}
	contains(t, body, "&lt;script&gt;alert(1)&lt;/script&gt;")
}

func TestRoutes(t *testing.T) {
	s := testServer(&fakeCollector{}, &fakeDetector{err: errors.New("down")})
	if code, body, _ := get(t, s, http.MethodGet, "/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz = %d %q", code, body)
	}
	if code, _, _ := get(t, s, http.MethodGet, "/nope"); code != http.StatusNotFound {
		t.Errorf("없는 주소 = %d, 기대 404", code)
	}
	if code, _, _ := get(t, s, http.MethodPost, "/"); code != http.StatusMethodNotAllowed {
		t.Errorf("POST / = %d, 기대 405", code)
	}
	if code, _, _ := get(t, s, http.MethodPost, "/topology"); code != http.StatusMethodNotAllowed {
		t.Errorf("POST /topology = %d, 기대 405", code)
	}
}

// 서비스 토폴로지: 기본 범위 5분을 한 번에 조회하고, 기본 namespace(shop)에서 나가는 선만 그린다.
func TestTopologyRequest(t *testing.T) {
	topo := &fakeTopology{resp: topoRows()}
	s := topoServer(topo, &fakeDetector{state: topoState()})
	code, body, header := get(t, s, http.MethodGet, "/topology")
	if code != http.StatusOK || !strings.HasPrefix(header.Get("Content-Type"), "text/html") {
		t.Fatalf("응답 = %d %s", code, header.Get("Content-Type"))
	}
	contains(t, body,
		`<meta http-equiv="refresh" content="5">`,
		`href="/topology?ns=shop&amp;range=5m" class="active"`, // 범위 버튼(5분)과 namespace 칩(shop)
		// 선: 상태 색(클래스), 굵기 단계, 화살표, 라벨
		`class="edge e-ok w1" data-from="shop/front" data-to="shop/cart"`,
		`class="edge e-slow w3" data-from="shop/cart" data-to="shop/redis"`,
		`marker-end="url(#arr-slow)"`, "5.0 ms", "150 ms",
		// 칸: 상태 색, 점선(연결 없음), 빗금(수집 실패), 감시 대상 아님, 외부 주소
		`class="box s-warn" transform`, "수집 실패 Pod 1개", `class="box s-up dashed"`, "연결 없음",
		`class="box s-up hatch"`, "수집 실패", `class="box s-none"`, "감시 대상 아님", `class="box s-ext"`, "10.1.1.1:443", "외부 주소",
		// 범례: 세 출처
		"메타데이터", "실제 연결 관측", "Active Probe", `href="/"`,
		// 제목과, 자동 갱신 뒤에도 지도 패널 스크롤 위치를 되살리는 표시
		"<title>서비스 토폴로지", `class="scroll" data-keep-scroll="map"`)
	if strings.Contains(body, "연결 지도") {
		t.Error("옛 이름(연결 지도)이 남아 있다")
	}
	if strings.Contains(body, `data-from="ops/mon"`) {
		t.Error("기본 namespace 밖에서 나가는 선을 그렸다")
	}
	if len(topo.reqs) != 1 || !topo.reqs[0].GetFrom().AsTime().Equal(at(60).Add(-5*time.Minute)) || !topo.reqs[0].GetTo().AsTime().Equal(at(60)) {
		t.Errorf("연결 조회 = %v", topo.reqs)
	}
}

func TestTopologyRequestOptions(t *testing.T) {
	topo := &fakeTopology{resp: topoRows()}
	s := topoServer(topo, &fakeDetector{state: topoState()})
	// ns=(빈 값)은 전체다. 주소에 ns가 없을 때(기본 namespace)와 구분한다.
	_, body, _ := get(t, s, http.MethodGet, "/topology?ns=")
	contains(t, body, `data-from="ops/mon"`, `href="/topology?ns=&amp;range=5m" class="active"`)

	_, body, _ = get(t, s, http.MethodGet, "/topology?ns=ops&range=1m&refresh=off")
	if strings.Contains(body, "http-equiv") {
		t.Error("refresh=off인데 자동 갱신 태그가 있다")
	}
	contains(t, body, `data-from="ops/mon"`, "자동 갱신 켜기", `href="/topology?ns=ops&amp;range=1m&amp;refresh=off" class="active"`)
	if strings.Contains(body, `data-from="shop/front"`) {
		t.Error("ops에서 나가지 않는 선을 그렸다")
	}
	if from := topo.reqs[len(topo.reqs)-1].GetFrom().AsTime(); !from.Equal(at(0)) {
		t.Errorf("1분 범위 조회 시작 = %v, 기대 %v", from, at(0))
	}
}

func TestTopologyRequestFailures(t *testing.T) {
	// Collector 조회 실패: 선 없이 모든 칸을 수집 실패로 그리고 알린다.
	s := topoServer(&fakeTopology{err: errors.New("unavailable")}, &fakeDetector{state: topoState()})
	code, body, _ := get(t, s, http.MethodGet, "/topology")
	if code != http.StatusOK {
		t.Fatalf("응답 = %d", code)
	}
	contains(t, body, "연결 정보를 가져오지 못함: query connections: unavailable", `class="box s-up hatch"`, `class="box s-warn hatch"`)
	if strings.Contains(body, "data-from=") { // 범례의 선 견본에는 data-from이 없다
		t.Error("연결 조회에 실패했는데 선을 그렸다")
	}

	// Detection Engine 조회 실패(받은 적 없음): 연결로만 칸을 만들고 상태 색을 칠하지 않는다.
	s = topoServer(&fakeTopology{resp: topoRows()}, &fakeDetector{err: errors.New("connection refused")})
	_, body, _ = get(t, s, http.MethodGet, "/topology")
	contains(t, body, "판정 정보를 가져오지 못함: get state: connection refused", "판정 정보 없음", `data-from="shop/front"`)

	// 둘 다 실패하면 안내만 보여 준다.
	s = topoServer(&fakeTopology{err: errors.New("unavailable")}, &fakeDetector{err: errors.New("down")})
	code, body, _ = get(t, s, http.MethodGet, "/topology")
	if code != http.StatusOK || !strings.Contains(body, "표시할 서비스가 없습니다") {
		t.Errorf("응답 = %d, 안내 없음", code)
	}
}

// 이름에 든 HTML 특수문자는 글자로 바꿔 적는다(html/template).
func TestTopologyEscapesText(t *testing.T) {
	rows := topoRows()
	rows.Connections[0].Service = "<script>alert(1)</script>"
	_, body, _ := get(t, topoServer(&fakeTopology{resp: rows}, &fakeDetector{state: topoState()}), http.MethodGet, "/topology")
	if strings.Contains(body, "<script>alert(1)") {
		t.Error("특수문자를 바꾸지 않았다")
	}
	contains(t, body, "&lt;script&gt;alert(1)")
}
