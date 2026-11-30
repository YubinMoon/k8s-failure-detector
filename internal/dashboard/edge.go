package dashboard

import (
	"sort"
	"time"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// 서비스 토폴로지의 선 판정: 연결 행을 선(보내는 서비스 → 받는 상대)과 Pod로 묶고,
// Pod마다 보고를 시간 순서로 보며 정상·지연·실패를 정한다. 화면 표시용이며 장애를 열지 않는다.

// edgeLevel은 보고 한 번이나 선 하나의 상태다. 숫자가 클수록 나쁘다.
type edgeLevel int

const (
	levelOK   edgeLevel = iota // 정상
	levelSlow                  // 지연: RTT가 기준 이상
	levelFail                  // 실패: 응답 없는 연결 시도나 재전송이 있음
)

// edgeRule은 선 판정 설정이다(EDGE_RTT_MS, EDGE_CONSECUTIVE, EDGE_STALE_AFTER).
type edgeRule struct {
	RTTMs       float64       // 이 RTT(ms) 이상이면 지연
	Consecutive int           // 상태를 바꾸는 연속 횟수
	StaleAfter  time.Duration // 마지막 관측이 이보다 오래되면 오래됨(최근 관측 없음)
}

// connSample은 Pod 하나가 상대 하나(선)로 연 연결을 보고 시각 하나에서 합친 값이다.
// 같은 서비스로 가는 주소가 여러 개(ClusterIP, Pod IP, 여러 포트)면 행이 여러 줄이라 더한다.
type connSample struct {
	At                                      time.Time
	Established, Connecting, Retransmitting uint32
	RTT                                     *float64 // 가장 큰 RTT(ms). 잰 값이 없으면 nil
}

// sampleLevel은 보고 한 번의 상태다. 실패를 먼저 본다: 재전송 중인 연결은 RTT가 높아도 실패다.
func sampleLevel(s connSample, rttMs float64) edgeLevel {
	switch {
	case s.Connecting > 0 || s.Retransmitting > 0:
		return levelFail
	case s.RTT != nil && *s.RTT >= rttMs:
		return levelSlow
	}
	return levelOK
}

// podEdge는 Pod 하나의 선 판정 결과다.
type podEdge struct {
	Pod    string      // <namespace>/<pod>
	Level  edgeLevel   // 판정한 상태
	Since  time.Time   // 이 상태로 바뀐 보고 시각. 처음부터 정상이면 zero
	Last   connSample  // 마지막 보고
	Recent []edgeLevel // 최근 보고의 상태(최대 연속 횟수만큼, 오래된 것부터). 툴팁의 판정 근거로 쓴다
}

// judgePod는 시각 오름차순 보고로 Pod 하나의 선 상태를 정한다. 처음 상태는 정상이다.
// 보고마다 최근 N번(N = 연속 횟수)을 본다.
//   - 올라가기: N번 모두 지금 상태보다 나쁘면, 그중 가장 좋은 상태로 바꾼다(N번 연속 실패면 실패, 연속 지연 이상이면 지연).
//   - 내려가기: N번 모두 지금 상태보다 좋으면, 그중 가장 나쁜 상태로 바꾼다(실패에서 벗어날 때도 N번 연속이어야 한다).
//
// RTT가 한 번 튀거나 재전송이 한 번 나서 색이 바뀌지 않게 하기 위해서다. 보고가 N번보다 적으면 바꾸지 않는다.
func judgePod(pod string, samples []connSample, rule edgeRule) podEdge {
	n := max(rule.Consecutive, 1) // 설정 검증이 1 이상을 보장한다. 0이 들어와도 범위를 벗어나지 않게 한다
	levels := make([]edgeLevel, len(samples))
	for i, s := range samples {
		levels[i] = sampleLevel(s, rule.RTTMs)
	}

	p := podEdge{Pod: pod, Level: levelOK}
	for i := n - 1; i < len(levels); i++ {
		window := levels[i+1-n : i+1]
		lo, hi := window[0], window[0]
		for _, l := range window {
			lo, hi = min(lo, l), max(hi, l)
		}
		switch {
		case lo > p.Level:
			p.Level, p.Since = lo, samples[i].At
		case hi < p.Level:
			p.Level, p.Since = hi, samples[i].At
		}
	}
	if len(samples) > 0 {
		p.Last = samples[len(samples)-1]
		p.Recent = levels[max(len(levels)-n, 0):]
	}
	return p
}

// edge는 서비스 토폴로지의 선 하나다.
type edge struct {
	From, To string    // 칸 ID. 서비스는 <namespace>/<service>, 이름을 붙이지 못한 상대는 ext:<주소>
	FromNS   string    // 연결을 연 Pod의 namespace. namespace 필터에 쓴다
	Remote   string    // 받는 쪽이 외부이면 상대 주소(ip:port), 아니면 ""
	Level    edgeLevel // Pod마다 판정한 상태 중 가장 나쁜 것
	Stale    bool      // 마지막 관측이 StaleAfter보다 오래됨(오래됨)
	Last     time.Time // 이 선의 마지막 관측 시각

	// 최근 값: 마지막 관측에서 StaleAfter 안에 보인 Pod들의 마지막 보고를 더한다.
	// 범위 초반에만 보인 Pod(지워진 복제본 등)의 연결 수가 지금 값에 섞이지 않게 하기 위해서다.
	Established, Connecting, Retransmitting uint32
	RTT                                     *float64 // 최근 RTT 중 가장 큰 값

	Decider podEdge // 상태를 정한 Pod(가장 나쁜 Pod)
	Pods    int     // 이 선의 연결을 연 Pod 수
}

// edgeKey는 선 하나를 가리킨다.
type edgeKey struct{ From, To string }

// edgeTarget은 연결 행의 받는 쪽 칸 ID다. 이름을 붙이지 못한 상대는 주소마다 외부 칸 하나다.
func edgeTarget(r *detpb.ConnectionRow) string {
	if r.GetRemoteService() == "" {
		return "ext:" + r.GetRemote()
	}
	return r.GetRemoteNamespace() + "/" + r.GetRemoteService()
}

// judgeEdges는 연결 행을 선으로 묶어 판정한다. 결과는 (From, To) 순서다. 행이 없으면 nil이다.
func judgeEdges(rows []*detpb.ConnectionRow, rule edgeRule, now time.Time) []edge {
	// 1) 선 → Pod → 보고 시각(Unix 나노초) 순으로 묶고, 같은 보고 시각의 행은 더한다.
	type key struct {
		edgeKey
		Pod string
	}
	samples := map[key]map[int64]*connSample{}
	info := map[edgeKey]edge{} // 선마다 FromNS, Remote
	for _, r := range rows {
		k := key{edgeKey{r.GetNamespace() + "/" + r.GetService(), edgeTarget(r)}, r.GetNamespace() + "/" + r.GetPod()}
		if samples[k] == nil {
			samples[k] = map[int64]*connSample{}
		}
		t := r.GetObservedAt().AsTime()
		s := samples[k][t.UnixNano()]
		if s == nil {
			s = &connSample{At: t}
			samples[k][t.UnixNano()] = s
		}
		s.Established += r.GetEstablished()
		s.Connecting += r.GetConnecting()
		s.Retransmitting += r.GetRetransmitting()
		s.RTT = maxPtr(s.RTT, r.RttMs)

		e := edge{From: k.From, To: k.To, FromNS: r.GetNamespace()}
		if r.GetRemoteService() == "" {
			e.Remote = r.GetRemote()
		}
		info[k.edgeKey] = e
	}

	// 2) Pod마다 시각순으로 판정한다.
	pods := map[edgeKey][]podEdge{}
	for k, byTime := range samples {
		var list []connSample
		for _, s := range byTime {
			list = append(list, *s)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].At.Before(list[j].At) })
		pods[k.edgeKey] = append(pods[k.edgeKey], judgePod(k.Pod, list, rule))
	}

	// 3) 선마다 가장 나쁜 Pod를 고르고 최근 값을 더한다.
	var out []edge
	for k, ps := range pods {
		e := info[k]
		e.Pods = len(ps)
		for _, p := range ps {
			if p.Last.At.After(e.Last) {
				e.Last = p.Last.At
			}
		}
		// 상태를 정할 Pod: 가장 나쁜 상태 → 마지막 관측이 늦은 Pod → Pod 이름순
		sort.Slice(ps, func(i, j int) bool {
			a, b := ps[i], ps[j]
			if a.Level != b.Level {
				return a.Level > b.Level
			}
			if !a.Last.At.Equal(b.Last.At) {
				return a.Last.At.After(b.Last.At)
			}
			return a.Pod < b.Pod
		})
		e.Decider, e.Level = ps[0], ps[0].Level
		for _, p := range ps {
			if e.Last.Sub(p.Last.At) > rule.StaleAfter {
				continue // 범위 초반에만 보인 Pod는 최근 값에 넣지 않는다
			}
			e.Established += p.Last.Established
			e.Connecting += p.Last.Connecting
			e.Retransmitting += p.Last.Retransmitting
			e.RTT = maxPtr(e.RTT, p.Last.RTT)
		}
		// 오래됨: 상태는 그대로 둔다. 연결 시도가 실패한 뒤 다시 시도하기까지는 소켓이 없어 행도 없기 때문이다.
		e.Stale = now.Sub(e.Last) > rule.StaleAfter
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].From != out[j].From {
			return out[i].From < out[j].From
		}
		return out[i].To < out[j].To
	})
	return out
}

// maxPtr은 두 값 중 큰 값이다. 한쪽이 nil이면 다른 쪽을 쓴다.
func maxPtr(a, b *float64) *float64 {
	switch {
	case a == nil:
		return b
	case b == nil || *a >= *b:
		return a
	}
	return b
}

// edgeWidth는 선 굵기 단계다. 연결 수(ESTABLISHED + SYN_SENT 소켓)가 1개 이하면 1, 2~3개면 2, 4개 이상이면 3이다.
func edgeWidth(e edge) int {
	switch n := e.Established + e.Connecting; {
	case n >= 4:
		return 3
	case n >= 2:
		return 2
	}
	return 1
}
