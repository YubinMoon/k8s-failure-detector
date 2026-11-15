// Package rate는 누적 카운터를 초당 변화량으로 바꾼다.
package rate

import (
	"time"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

type sample struct {
	value uint64
	at    time.Time
}

// Tracker는 key별 직전 샘플을 기억한다. 고루틴 하나에서만 쓴다.
type Tracker struct{ last map[string]sample }

func NewTracker() *Tracker { return &Tracker{last: map[string]sample{}} }

// Rate는 key의 누적 카운터 value를 기록하고 직전 샘플 이후 초당 증가량을 돌려준다.
// reason이 MISSING_REASON_UNSPECIFIED일 때만 perSec가 유효하다.
func (t *Tracker) Rate(key string, value uint64, now time.Time) (perSec float64, reason pb.MissingReason) {
	prev, ok := t.last[key]
	elapsed := now.Sub(prev.at).Seconds()
	if ok && elapsed <= 0 {
		// 경과 시간이 없으면 계산할 수 없다. 직전 샘플을 기준으로 남겨 둔다.
		return 0, pb.MissingReason_MISSING_REASON_FIRST_SAMPLE
	}
	t.last[key] = sample{value, now}
	switch {
	case !ok:
		return 0, pb.MissingReason_MISSING_REASON_FIRST_SAMPLE
	case value < prev.value:
		return 0, pb.MissingReason_MISSING_REASON_COUNTER_RESET
	}
	return float64(value-prev.value) / elapsed, pb.MissingReason_MISSING_REASON_UNSPECIFIED
}

// Prune은 마지막 샘플 시각이 cutoff보다 이른 key를 지운다.
func (t *Tracker) Prune(cutoff time.Time) {
	for key, s := range t.last {
		if s.at.Before(cutoff) {
			delete(t.last, key)
		}
	}
}
