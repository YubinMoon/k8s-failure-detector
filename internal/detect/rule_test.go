package detect

import (
	"testing"
	"time"
)

// marks는 5초 간격(at(0), at(5), ...)의 점 목록을 만든다.
func marks(ms ...mark) []point {
	var out []point
	for i, m := range ms {
		out = append(out, point{At: at(i * 5), Target: "p", Mark: m})
	}
	return out
}

func TestJudge(t *testing.T) {
	const n, m = 3, 3
	stale := 20 * time.Second
	tests := []struct {
		name   string
		points []point
		now    time.Time // 마지막 점 바로 뒤가 기본
		want   verdict
	}{
		{"최근 N개 위반이면 발생", marks(good, bad, bad, bad), time.Time{}, verdictFire},
		{"N-1개 위반이면 발생하지 않음", marks(good, good, bad, bad), time.Time{}, verdictKeep},
		{"위반·정상이 섞이면 유지", marks(bad, bad, good, bad), time.Time{}, verdictKeep},
		{"최근 M개 정상이면 복구", marks(bad, bad, good, good, good), time.Time{}, verdictRecover},
		{"샘플 부족은 유지", marks(good, good), time.Time{}, verdictKeep},
		{"값 없는 샘플은 건너뜀", marks(bad, skip, bad, skip, bad), time.Time{}, verdictFire},
		{"값 없는 샘플만 있으면 보류", marks(skip, skip, skip), time.Time{}, verdictStale},
		{"샘플이 없으면 보류", nil, time.Time{}, verdictStale},
		// 마지막 값 있는 샘플(at(10))이 STALE_AFTER(20s)보다 오래되었다.
		{"오래된 샘플이면 보류", marks(bad, bad, bad), at(31), verdictStale},
		{"STALE_AFTER와 같으면 오래되지 않음", marks(bad, bad, bad), at(30), verdictFire},
		// 최근 샘플이 값 없는 샘플이어도, 값이 있는 마지막 샘플 시각으로 오래됨을 본다.
		{"값 있는 최근 샘플이 오래됨", marks(bad, bad, bad, skip, skip, skip, skip, skip), at(36), verdictStale},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := tt.now
			if now.IsZero() {
				now = at(len(tt.points)*5 + 1)
			}
			got := judge(tt.points, now, n, m, stale)
			if got.Verdict != tt.want {
				t.Errorf("verdict = %v, 기대 %v", got.Verdict, tt.want)
			}
		})
	}
}

// 발생이면 연속 위반의 첫 샘플 시각, 마지막 위반 시각, 판정에 쓴 최근 N개를 돌려준다.
func TestJudgeFireDetails(t *testing.T) {
	pts := marks(good, bad, skip, bad, bad, bad)
	got := judge(pts, at(30), 3, 2, 20*time.Second)
	if got.Verdict != verdictFire {
		t.Fatalf("verdict = %v", got.Verdict)
	}
	if !got.Start.Equal(at(5)) {
		t.Errorf("Start = %v, 기대 %v (연속 위반의 첫 샘플)", got.Start, at(5))
	}
	if !got.LastBad.Equal(at(25)) {
		t.Errorf("LastBad = %v, 기대 %v", got.LastBad, at(25))
	}
	if len(got.Recent) != 3 || !got.Recent[0].At.Equal(at(15)) {
		t.Errorf("Recent = %v, 기대 최근 3개(at(15)부터)", got.Recent)
	}

	rec := judge(marks(bad, good, good), at(15), 3, 2, 20*time.Second)
	if rec.Verdict != verdictRecover || len(rec.Recent) != 2 {
		t.Errorf("복구 판정은 최근 M개를 돌려준다: %+v", rec)
	}
}

// 유지 판정에서도 값이 있는 마지막 샘플이 위반인지 정상인지 알려 준다(노드 문제로 번지는 중인지 볼 때 쓴다).
func TestJudgeLastMark(t *testing.T) {
	if got := judge(marks(good, bad, bad), at(15), 3, 3, 20*time.Second); got.Verdict != verdictKeep || got.Last != bad {
		t.Errorf("위반이 이어지는 중 = %+v, 기대 유지·마지막 위반", got)
	}
	if got := judge(marks(bad, bad, good), at(15), 3, 3, 20*time.Second); got.Verdict != verdictKeep || got.Last != good {
		t.Errorf("정상으로 돌아오는 중 = %+v, 기대 유지·마지막 정상", got)
	}
}
