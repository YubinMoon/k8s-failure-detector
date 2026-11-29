package detect

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
)

func finding(severity, title string, last int) Finding {
	return Finding{
		Rule: RuleServiceUnavailable, Target: "service:shop/cartservice",
		Severity: severity, Title: title,
		StartedAt: at(0), LastViolationAt: at(last),
		Affected: []string{"service:shop/cartservice"},
		Evidence: Evidence{Source: "agent_probe", Metric: "probe_result", Required: 3, Note: title},
	}
}

func TestBookFireAndSuppressDuplicate(t *testing.T) {
	b := newBook(10)
	b.fire(finding(Warning, "cart 일부 실패", 10), at(11))
	b.fire(finding(Warning, "cart 일부 실패", 15), at(16))

	list := b.snapshot()
	if len(list) != 1 {
		t.Fatalf("장애 %d개, 기대 1개 (중복 억제)", len(list))
	}
	inc := list[0]
	if inc.ID != 1 || inc.State != Firing || inc.Severity != Warning {
		t.Errorf("새 장애 값이 다르다: %+v", inc)
	}
	if !inc.StartedAt.Equal(at(0)) || !inc.DetectedAt.Equal(at(11)) {
		t.Errorf("started_at·detected_at은 처음 연 값을 유지해야 한다: %v, %v", inc.StartedAt, inc.DetectedAt)
	}
	if !inc.LastViolationAt.Equal(at(15)) {
		t.Errorf("마지막 위반 시각 = %v, 기대 %v", inc.LastViolationAt, at(15))
	}
	if len(inc.Changes) != 0 {
		t.Errorf("같은 심각도·제목이면 변경 기록이 없어야 한다: %v", inc.Changes)
	}
}

func TestBookSeverityChange(t *testing.T) {
	b := newBook(10)
	b.fire(finding(Warning, "cart 일부 실패", 10), at(11))
	before := b.snapshot()
	b.fire(finding(Critical, "cart 전체 실패", 15), at(16))

	inc := b.find(RuleServiceUnavailable, "service:shop/cartservice")
	if inc == nil || inc.ID != 1 {
		t.Fatalf("같은 장애에서 심각도를 바꿔야 한다: %+v", inc)
	}
	if inc.Severity != Critical || inc.Title != "cart 전체 실패" {
		t.Errorf("심각도·제목 = %s, %s", inc.Severity, inc.Title)
	}
	if len(inc.Changes) != 1 {
		t.Fatalf("변경 기록 %d개, 기대 1개", len(inc.Changes))
	}
	c := inc.Changes[0]
	if !c.At.Equal(at(16)) || c.Severity != Critical || c.Note != "cart 일부 실패 → cart 전체 실패" {
		t.Errorf("변경 기록이 다르다: %+v", c)
	}
	// 앞서 만든 결과는 바뀌지 않는다.
	if before[0].Severity != Warning || len(before[0].Changes) != 0 {
		t.Errorf("이전 결과가 바뀌었다: %+v", before[0])
	}
}

func TestBookResolveAndRecur(t *testing.T) {
	b := newBook(10)
	b.resolve(RuleServiceUnavailable, "service:shop/cartservice", Evidence{Note: "정상"}, at(1)) // 열린 장애 없음: 무시
	b.fire(finding(Critical, "cart 전체 실패", 10), at(11))
	b.resolve(RuleServiceUnavailable, "service:shop/cartservice", Evidence{Source: "agent_probe", Note: "healthy 3회 연속"}, at(30))

	if b.find(RuleServiceUnavailable, "service:shop/cartservice") != nil {
		t.Error("닫힌 장애가 열린 장애로 남아 있다")
	}
	list := b.snapshot()
	if len(list) != 1 {
		t.Fatalf("장애 %d개, 기대 1개", len(list))
	}
	inc := list[0]
	if inc.State != Resolved || !inc.RecoveredAt.Equal(at(30)) || inc.RecoveryEvidence == nil || inc.RecoveryEvidence.Note != "healthy 3회 연속" {
		t.Errorf("복구 기록이 다르다: %+v", inc)
	}

	// 닫힌 뒤 다시 만족되면 새 번호로 연다.
	b.fire(finding(Critical, "cart 전체 실패", 50), at(51))
	list = b.snapshot()
	if len(list) != 2 || list[0].ID != 2 || list[0].State != Firing || list[1].ID != 1 {
		t.Errorf("재발은 새 번호, 최근 것부터: %+v", list)
	}
}

func TestBookHistoryLimit(t *testing.T) {
	b := newBook(2)
	for i := range 3 {
		b.fire(finding(Warning, "cart", i*10), at(i*10))
		b.resolve(RuleServiceUnavailable, "service:shop/cartservice", Evidence{}, at(i*10+5))
	}
	b.fire(Finding{Rule: RuleNodeUnreachable, Target: "node:node-a", Severity: Critical, Title: "node-a"}, at(40))

	list := b.snapshot()
	var ids []uint64
	for _, inc := range list {
		ids = append(ids, inc.ID)
	}
	// 열린 장애(4)는 모두, 닫힌 장애는 최근 2개(3, 2)만 남는다.
	if len(ids) != 3 || ids[0] != 4 || ids[1] != 3 || ids[2] != 2 {
		t.Errorf("장애 번호 = %v, 기대 [4 3 2]", ids)
	}
}

// 열린 장애의 심각도는 낮추지 않는다. 낮은 심각도로 판정되면 제목·심각도는 그대로 두고 근거만 최신으로 바꾼다.
func TestBookNoSeverityDowngrade(t *testing.T) {
	b := newBook(10)
	b.fire(finding(Critical, "cart 전체 실패", 10), at(11))
	b.fire(finding(Warning, "cart 일부 실패", 15), at(16))

	inc := b.find(RuleServiceUnavailable, "service:shop/cartservice")
	if inc == nil || inc.Severity != Critical || inc.Title != "cart 전체 실패" {
		t.Fatalf("심각도·제목을 낮췄다: %+v", inc)
	}
	if len(inc.Changes) != 0 {
		t.Errorf("바뀐 것이 없으므로 변경 기록이 없어야 한다: %v", inc.Changes)
	}
	if inc.Evidence.Note != "cart 일부 실패" || !inc.LastViolationAt.Equal(at(15)) {
		t.Errorf("근거와 마지막 위반 시각은 최신이어야 한다: %q, %v", inc.Evidence.Note, inc.LastViolationAt)
	}
}

// 변경 로그에는 같은 판정의 제목과 근거가 함께 담겨야 한다(근거를 바꾼 뒤에 로그를 남긴다).
func TestBookChangeLogHasLatestEvidence(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(old)

	b := newBook(10)
	b.fire(finding(Warning, "cart 일부 실패", 10), at(11))
	buf.Reset()
	b.fire(finding(Critical, "cart 전체 실패", 15), at(16))

	var line struct {
		Msg      string   `json:"msg"`
		Incident Incident `json:"incident"`
	}
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("로그를 읽지 못함: %v (%s)", err, buf.String())
	}
	if line.Msg != "incident changed" || line.Incident.Title != "cart 전체 실패" {
		t.Fatalf("변경 로그 = %s", buf.String())
	}
	if line.Incident.Evidence.Note != "cart 전체 실패" || !line.Incident.LastViolationAt.Equal(at(15)) {
		t.Errorf("변경 로그의 근거가 이전 판정의 것이다: %q, %v", line.Incident.Evidence.Note, line.Incident.LastViolationAt)
	}
}
