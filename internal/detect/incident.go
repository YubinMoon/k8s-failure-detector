package detect

import (
	"cmp"
	"log/slog"
	"slices"
	"time"
)

// 규칙 이름
const (
	RuleCPUHigh            = "cpu_high"
	RuleMemoryHigh         = "memory_high"
	RuleServiceUnavailable = "service_unavailable"
	RuleLatencyHigh        = "latency_high"
	RuleNodeNetwork        = "node_network_degraded"
	RuleNodeUnreachable    = "node_unreachable"
)

// 심각도와 장애 상태
const (
	Warning  = "warning"
	Critical = "critical"

	Firing   = "firing"
	Resolved = "resolved"
)

// Incident는 장애 기록 하나다. Dashboard와 로그에 같은 구성으로 내보낸다.
type Incident struct {
	ID               uint64    `json:"id"` // Detection Engine 시작 후 1부터 증가
	Rule             string    `json:"rule"`
	Target           string    `json:"target"` // service:<ns>/<svc>, node:<노드>, path:<출발>-><대상>
	Severity         string    `json:"severity"`
	State            string    `json:"state"`
	Title            string    `json:"title"`                 // 화면용 한 줄 요약
	StartedAt        time.Time `json:"started_at"`            // 연속 위반의 첫 샘플 관측 시각
	DetectedAt       time.Time `json:"detected_at"`           // 발생으로 판정한 시각 (Detection Engine 시계)
	LastViolationAt  time.Time `json:"last_violation_at"`     // 마지막으로 위반한 샘플의 관측 시각
	RecoveredAt      time.Time `json:"recovered_at,omitzero"` // 복구로 판정한 시각, 열려 있으면 비움
	Affected         []string  `json:"affected"`              // 영향받는 서비스·노드 (target과 같은 표기)
	Evidence         Evidence  `json:"evidence"`              // 발생 근거, 진행 중에는 최신 근거
	RecoveryEvidence *Evidence `json:"recovery_evidence,omitempty"`
	Changes          []Change  `json:"changes,omitempty"` // 심각도·원인 분류 변경 기록
}

// Evidence는 판정 근거다.
type Evidence struct {
	Source    string           `json:"source"` // agent_probe, cgroup, procfs, kubernetes_api, heartbeat, node_probe
	Metric    string           `json:"metric"`
	Threshold *float64         `json:"threshold,omitempty"` // 결과 분류로 판정하는 규칙은 비움
	Required  int              `json:"required,omitzero"`   // 필요한 연속 샘플 수. 0이면 비움(Heartbeat 규칙)
	Note      string           `json:"note"`                // 판정 이유
	Samples   []EvidenceSample `json:"samples"`
}

// EvidenceSample은 판정에 쓴 샘플 하나다.
type EvidenceSample struct {
	ObservedAt time.Time `json:"observed_at"`
	Target     string    `json:"target"`
	Value      *float64  `json:"value,omitempty"`
	Result     string    `json:"result,omitempty"`
}

// Change는 장애가 열린 동안 심각도나 원인 분류가 바뀐 기록이다.
type Change struct {
	At       time.Time `json:"at"`
	Severity string    `json:"severity"`
	Note     string    `json:"note"`
}

// Finding은 규칙이 "발생"으로 판정한 내용이다. book.fire에 넘긴다.
type Finding struct {
	Rule, Target, Severity, Title string
	StartedAt, LastViolationAt    time.Time
	Affected                      []string
	Evidence                      Evidence
}

// book은 열린 장애와 최근 닫힌 장애를 보관한다. 판정 루프 고루틴 하나에서만 쓴다.
type book struct {
	history int                  // 보관할 닫힌 장애 수
	nextID  uint64               // 마지막으로 쓴 번호
	open    map[string]*Incident // 열린 장애. 키는 (규칙, 대상)
	closed  []*Incident          // 닫힌 장애, 오래된 것부터
}

func newBook(history int) *book {
	return &book{history: history, open: map[string]*Incident{}}
}

func bookKey(rule, target string) string { return rule + " " + target }

// find는 (규칙, 대상)의 열린 장애를 돌려준다. 없으면 nil. 돌려받은 값은 읽기만 한다.
func (b *book) find(rule, target string) *Incident {
	return b.open[bookKey(rule, target)]
}

// fire는 발생 판정을 반영한다.
//   - 열린 장애가 없으면 새 번호로 연다.
//   - 이미 열려 있으면 새 장애를 만들지 않고(중복 억제) 최신 근거와 마지막 위반 시각만 바꾼다.
//     심각도나 제목(원인 분류)이 바뀌었으면 변경 기록을 남긴다. 단, 심각도를 낮추는 변경은 하지 않는다.
func (b *book) fire(f Finding, now time.Time) {
	if inc := b.open[bookKey(f.Rule, f.Target)]; inc != nil {
		// 심각도는 높아질 때만 바꾼다. 복구 직전에 일부 근거가 먼저 회복되면(예: 노드가 네트워크에 다시 붙었지만
		// Heartbeat는 아직 오지 않음) 낮은 분류가 나오는데, 이때 장애 기록이 낮은 심각도로 남지 않도록
		// 제목과 심각도는 그대로 두고 근거만 최신으로 바꾼다.
		downgrade := inc.Severity == Critical && f.Severity == Warning
		changed := !downgrade && (inc.Severity != f.Severity || inc.Title != f.Title)
		if changed {
			note := inc.Severity + " → " + f.Severity
			if inc.Title != f.Title {
				note = inc.Title + " → " + f.Title
			}
			inc.Changes = append(inc.Changes, Change{At: now, Severity: f.Severity, Note: note})
			inc.Severity, inc.Title = f.Severity, f.Title
		}
		inc.LastViolationAt = f.LastViolationAt
		inc.Affected = f.Affected
		inc.Evidence = f.Evidence
		if changed {
			// 근거를 바꾼 뒤에 남겨야 로그의 제목과 근거가 같은 판정에서 나온다.
			slog.Info("incident changed", "incident", *inc)
		}
		return
	}

	b.nextID++
	inc := &Incident{
		ID: b.nextID, Rule: f.Rule, Target: f.Target, Severity: f.Severity, State: Firing, Title: f.Title,
		StartedAt: f.StartedAt, DetectedAt: now, LastViolationAt: f.LastViolationAt,
		Affected: f.Affected, Evidence: f.Evidence,
	}
	b.open[bookKey(f.Rule, f.Target)] = inc
	slog.Info("incident opened", "incident", *inc)
}

// resolve는 (규칙, 대상)의 열린 장애를 복구 시각과 근거를 적어 닫는다. 열린 장애가 없으면 아무것도 하지 않는다.
func (b *book) resolve(rule, target string, ev Evidence, now time.Time) {
	key := bookKey(rule, target)
	inc := b.open[key]
	if inc == nil {
		return
	}
	inc.State = Resolved
	inc.RecoveredAt = now
	inc.RecoveryEvidence = &ev
	delete(b.open, key)
	b.closed = append(b.closed, inc)
	if len(b.closed) > b.history {
		b.closed = b.closed[len(b.closed)-b.history:]
	}
	slog.Info("incident resolved", "incident", *inc)
}

// snapshot은 열린 장애 전부와 보관 중인 닫힌 장애의 복사본을 최근 것(번호가 큰 것)부터 돌려준다.
// 판정 결과에 넣어 GetState가 읽으므로, 이후 book이 바뀌어도 결과는 바뀌지 않게 복사한다.
func (b *book) snapshot() []Incident {
	var out []Incident
	add := func(inc *Incident) {
		c := *inc
		// Changes는 장애가 열린 동안 뒤에 덧붙이므로 따로 복사한다. 나머지 목록은 통째로 바꾸기만 한다.
		c.Changes = slices.Clone(inc.Changes)
		out = append(out, c)
	}
	for _, inc := range b.open {
		add(inc)
	}
	for _, inc := range b.closed {
		add(inc)
	}
	slices.SortFunc(out, func(a, b Incident) int { return cmp.Compare(b.ID, a.ID) })
	return out
}
