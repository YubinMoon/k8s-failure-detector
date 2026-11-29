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
)

// testServer는 at(60)을 현재 시각으로 쓰는 처리기를 만든다(자동 갱신 5초, 제한 시간 2초).
func testServer(col *fakeCollector, det *fakeDetector) *Server {
	cfg := config.DashboardConfig{RefreshInterval: 5 * time.Second, QueryTimeout: 2 * time.Second, StateStaleAfter: 15 * time.Second}
	return NewServer(cfg, col, det, func() time.Time { return at(60) })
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
		"응답 지연", "메모리", "<polyline", `data-svc="shop/cart"`, `data-tip="cart · WARN`)
	// 1분 범위는 한 번에 조회한다.
	if len(col.reqs) != 1 || !col.reqs[0].GetFrom().AsTime().Equal(at(0)) || !col.reqs[0].GetTo().AsTime().Equal(at(60)) {
		t.Errorf("Collector 조회 = %v", col.reqs)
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
}
