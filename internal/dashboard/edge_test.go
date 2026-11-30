package dashboard

import (
	"reflect"
	"strings"
	"testing"
	"time"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// testRule은 서비스 토폴로지 기본 설정이다(지연 100 ms, 3회 연속, 20초 넘으면 오래됨).
var testRule = edgeRule{RTTMs: 100, Consecutive: 3, StaleAfter: 20 * time.Second}

// seq는 글자마다 5초 간격 보고를 만든다. O: 정상(RTT 5 ms), S: 지연(RTT 150 ms), F: 실패(연결 시도 1).
func seq(s string) []connSample {
	var out []connSample
	for i, c := range s {
		x := connSample{At: at(i * 5), Established: 1}
		switch c {
		case 'O':
			x.RTT = f64(5)
		case 'S':
			x.RTT = f64(150)
		case 'F':
			x.Established, x.Connecting = 0, 1
		}
		out = append(out, x)
	}
	return out
}

func TestSampleLevel(t *testing.T) {
	tests := []struct {
		name string
		s    connSample
		want edgeLevel
	}{
		{"정상", connSample{Established: 1, RTT: f64(5)}, levelOK},
		{"RTT 없음", connSample{Established: 1}, levelOK},
		{"RTT가 기준과 같으면 지연", connSample{Established: 1, RTT: f64(100)}, levelSlow},
		{"응답 없는 연결 시도", connSample{Connecting: 1}, levelFail},
		{"재전송은 RTT가 높아도 실패", connSample{Established: 1, Retransmitting: 1, RTT: f64(300)}, levelFail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sampleLevel(tt.s, 100); got != tt.want {
				t.Errorf("상태 = %v, 기대 %v", got, tt.want)
			}
		})
	}
}

// 선 상태는 같은 상태가 연속 횟수만큼 이어져야 바뀌고, 벗어날 때도 같은 횟수만큼 연속으로 벗어나야 한다.
func TestJudgePod(t *testing.T) {
	tests := []struct {
		name  string
		seq   string
		want  edgeLevel
		since int // 상태가 바뀐 보고 순번. -1이면 처음부터 정상
	}{
		{"연속 횟수 미달", "FF", levelOK, -1},
		{"중간에 끊긴 실패", "FFOFF", levelOK, -1},
		{"3회 연속 실패", "OFFF", levelFail, 3},
		{"3회 연속 지연", "SSS", levelSlow, 2},
		{"지연과 실패가 섞이면 지연", "SFS", levelSlow, 2},
		{"실패 뒤 정상 2회는 실패 유지", "FFFOO", levelFail, 2},
		{"실패 사이 정상 한 번은 실패 유지", "FFFOFO", levelFail, 2},
		{"실패 뒤 정상 3회면 정상", "FFFOOO", levelOK, 5},
		{"실패에서 벗어날 때 지연이 섞이면 지연", "FFFSOS", levelSlow, 5},
		{"지연 중 실패 3회면 실패", "SSSFFF", levelFail, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := judgePod("shop/front-1", seq(tt.seq), testRule)
			var since time.Time
			if tt.since >= 0 {
				since = at(tt.since * 5)
			}
			if p.Level != tt.want || !p.Since.Equal(since) {
				t.Errorf("상태 %v (바뀐 시각 %v), 기대 %v (%v)", p.Level, p.Since, tt.want, since)
			}
			// 근거로 보여 줄 최근 보고: 최대 연속 횟수만큼, 오래된 것부터
			n := min(len(tt.seq), 3)
			if len(p.Recent) != n || p.Last.At != at((len(tt.seq)-1)*5) || p.Pod != "shop/front-1" {
				t.Errorf("최근 %v, 마지막 %v", p.Recent, p.Last.At)
			}
		})
	}
	// 연속 횟수 1이면 마지막 보고가 곧 상태다.
	one := testRule
	one.Consecutive = 1
	if p := judgePod("p", seq("OOF"), one); p.Level != levelFail || !reflect.DeepEqual(p.Recent, []edgeLevel{levelFail}) {
		t.Errorf("연속 1회 = %+v", p)
	}
}

// crow는 shop namespace Pod의 연결 행이다(노드 node-a). to가 ""이면 이름을 붙이지 못한 상대다.
func crow(sec int, pod, svc, remote, to string, est, connecting, retr uint32, rtt *float64) *detpb.ConnectionRow {
	ns, name, _ := strings.Cut(to, "/")
	return &detpb.ConnectionRow{
		ObservedAt: tsAt(sec), Node: "node-a", Namespace: "shop", Pod: pod, Service: svc,
		Remote: remote, RemoteNamespace: ns, RemoteService: name,
		Established: est, Connecting: connecting, Retransmitting: retr, RttMs: rtt,
	}
}

// 연결 행을 (보내는 서비스, 받는 상대)로 묶어 선 하나로 만든다. 복제본은 Pod마다 판정해 가장 나쁜 상태를 쓴다.
func TestJudgeEdges(t *testing.T) {
	var rs []*detpb.ConnectionRow
	// front-1은 cart로 두 주소(ClusterIP, Pod IP)를 쓴다. 같은 보고의 두 행은 합친다. 순서가 섞여 와도 시각순으로 본다.
	for _, sec := range []int{55, 50, 45} {
		rs = append(rs, crow(sec, "front-1", "front", "10.96.0.10:7070", "shop/cart", 1, 0, 0, f64(5)),
			crow(sec, "front-1", "front", "10.0.0.5:7070", "shop/cart", 1, 0, 0, f64(8)))
	}
	for _, sec := range []int{45, 50, 55} {
		rs = append(rs, crow(sec, "front-2", "front", "10.96.0.10:7070", "shop/cart", 0, 1, 0, nil)) // 3회 연속 응답 없음
	}
	// front-0은 범위 초반에만 보였다(지워진 복제본). 판정에는 쓰지만 최근 값(연결 수)에는 넣지 않는다.
	for _, sec := range []int{0, 5, 10} {
		rs = append(rs, crow(sec, "front-0", "front", "10.96.0.10:7070", "shop/cart", 5, 0, 0, f64(3)))
	}
	rs = append(rs, crow(50, "front-1", "front", "10.1.1.1:443", "", 1, 0, 0, f64(40)),
		crow(55, "front-1", "front", "10.1.1.1:443", "", 1, 0, 0, f64(42)))
	// checkout은 실패한 뒤 소켓이 없어졌다(다시 시도하기 전). 관측 없음이어도 실패로 둔다.
	for _, sec := range []int{0, 5, 10} {
		rs = append(rs, crow(sec, "checkout-1", "checkout", "10.96.0.10:7070", "shop/cart", 0, 1, 0, nil))
	}

	got := judgeEdges(rs, testRule, at(60))
	if len(got) != 3 {
		t.Fatalf("선 %d개, 기대 3개: %+v", len(got), got)
	}
	co, ext, fc := got[0], got[1], got[2] // (From, To) 순서
	if co.From != "shop/checkout" || co.To != "shop/cart" || co.Level != levelFail || !co.Stale || !co.Last.Equal(at(10)) {
		t.Errorf("checkout → cart = %+v", co)
	}
	if ext.From != "shop/front" || ext.To != "ext:10.1.1.1:443" || ext.Remote != "10.1.1.1:443" || ext.Level != levelOK ||
		ext.Stale || ext.RTT == nil || *ext.RTT != 42 {
		t.Errorf("front → 외부 = %+v", ext)
	}
	if fc.From != "shop/front" || fc.To != "shop/cart" || fc.FromNS != "shop" || fc.Level != levelFail || fc.Stale ||
		fc.Decider.Pod != "shop/front-2" || fc.Pods != 3 || !fc.Last.Equal(at(55)) {
		t.Errorf("front → cart = %+v", fc)
	}
	// 최근 값: front-1(연결 2, RTT 8)과 front-2(연결 시도 1)의 마지막 보고. front-0은 넣지 않는다.
	if fc.Established != 2 || fc.Connecting != 1 || fc.Retransmitting != 0 || fc.RTT == nil || *fc.RTT != 8 {
		t.Errorf("front → cart 최근 값 = 연결 %d, 시도 %d, 재전송 %d, RTT %v", fc.Established, fc.Connecting, fc.Retransmitting, show(fc.RTT))
	}
	if judgeEdges(nil, testRule, at(60)) != nil {
		t.Error("연결 행이 없는데 선이 있다")
	}
}

// 선 굵기는 연결 수(ESTABLISHED + SYN_SENT)로 정한다: 1개, 2~3개, 4개 이상.
func TestEdgeWidth(t *testing.T) {
	for _, tt := range []struct {
		est, conn uint32
		want      int
	}{{0, 0, 1}, {1, 0, 1}, {0, 1, 1}, {2, 1, 2}, {3, 0, 2}, {3, 1, 3}, {10, 0, 3}} {
		if got := edgeWidth(edge{Established: tt.est, Connecting: tt.conn}); got != tt.want {
			t.Errorf("연결 %d + 시도 %d: 굵기 %d, 기대 %d", tt.est, tt.conn, got, tt.want)
		}
	}
}
