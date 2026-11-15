package rate

import (
	"testing"
	"time"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

const (
	valid = pb.MissingReason_MISSING_REASON_UNSPECIFIED
	first = pb.MissingReason_MISSING_REASON_FIRST_SAMPLE
	reset = pb.MissingReason_MISSING_REASON_COUNTER_RESET
)

func TestRate(t *testing.T) {
	t0 := time.Now()
	steps := []struct {
		name       string
		value      uint64
		after      time.Duration // t0 기준
		wantPerSec float64
		wantReason pb.MissingReason
	}{
		{"첫 샘플", 1000, 0, 0, first},
		{"10초 뒤 +1000", 2000, 10 * time.Second, 100, valid},
		{"같은 시각 재호출", 9000, 10 * time.Second, 0, first},
		{"직전 샘플(2000@10s)이 기준으로 남음", 2500, 20 * time.Second, 50, valid},
		{"값 감소", 100, 30 * time.Second, 0, reset},
		{"리셋 뒤 새 기준(100@30s)", 400, 40 * time.Second, 30, valid},
		{"변화 없음은 0", 400, 50 * time.Second, 0, valid},
	}
	tr := NewTracker()
	for _, s := range steps {
		got, reason := tr.Rate("k", s.value, t0.Add(s.after))
		if reason != s.wantReason || (reason == valid && got != s.wantPerSec) {
			t.Errorf("%s: (%v, %v), 기대 (%v, %v)", s.name, got, reason, s.wantPerSec, s.wantReason)
		}
	}
}

func TestPrune(t *testing.T) {
	t0 := time.Now()
	tr := NewTracker()
	tr.Rate("old", 1, t0)
	tr.Rate("new", 1, t0.Add(10*time.Second))
	tr.Prune(t0.Add(10 * time.Second)) // cutoff와 같은 시각의 key는 남는다

	if _, reason := tr.Rate("old", 2, t0.Add(20*time.Second)); reason != first {
		t.Errorf("지운 key: %v, 기대 %v", reason, first)
	}
	if got, reason := tr.Rate("new", 11, t0.Add(20*time.Second)); reason != valid || got != 1 {
		t.Errorf("남긴 key: (%v, %v), 기대 (1, %v)", got, reason, valid)
	}
}
