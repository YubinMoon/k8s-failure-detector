package dashboard

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// 장애: 진행 중 카드, 최근 복구 목록, 판정 근거 칩, 장애 타임라인.

// IncidentView는 장애 한 건이다. 카드의 시각은 "15:04:05"(UTC) 형식이고, 없으면 ""다.
type IncidentView struct {
	ID                    uint64
	Severity, Class, Icon string // Severity는 WARNING, CRITICAL
	Title, Target, Tip    string
	Aff                   string        // 영향받는 대상(공백으로 구분). 마우스를 올리면 이 칸들을 강조한다
	Affected              []AffectedTag // 화면에 보이는 영향 대상
	MoreAffected          int           // 툴팁으로 넘긴 나머지 개수
	MoreTip               string
	Started, DetectDelay  string // 발생 시각, 발생부터 탐지까지
	Elapsed, Recovered    string // 진행(복구했으면 지속) 시간, 복구 시각
	Evidence              EvidenceView
	Recovery              *EvidenceView // 복구 근거. 진행 중이면 nil
	Changes               []ChangeView
}

// AffectedTag는 영향 대상 태그 하나다. 노드는 점선 테두리로 구분한다.
type AffectedTag struct {
	Name string
	Node bool
}

// EvidenceView는 판정 근거 한 줄이다. 샘플은 값 칩으로, 출처·규칙 설명은 툴팁으로 보여 준다.
type EvidenceView struct {
	Label string // 복구한 장애에서 두 근거를 구분하는 말(발생, 복구)
	Crit  string // 기준과 연속 횟수(예: ≥ 80% · 3회). 없으면 ""
	Note  string
	Chips []Chip
	Tip   string
}

// Chip은 근거 샘플 하나다. Class는 over(기준 이상), bad(실패 결과), ok(정상 값) 중 하나이거나 ""다.
type Chip struct {
	Text, Class, Tip string
}

// ChangeView는 심각도·원인 분류 변경 기록 하나다.
type ChangeView struct {
	At, Severity, Class, Note, Tip string
}

// Timeline은 장애 타임라인이다. 겹치는 장애는 다음 줄(Lane)에 놓는다.
type Timeline struct {
	Lanes int
	Bars  []TimelineBar
}

// TimelineBar는 장애 막대 하나다. 위치는 타임라인 폭 대비 %다.
// Pre는 발생부터 탐지까지(옅게), On은 탐지부터 복구(또는 지금)까지(진하게)의 길이다.
type TimelineBar struct {
	ID            uint64
	Label, Class  string // Class는 심각도(warning, critical)
	Tip, Aff      string
	Lane          int
	Left, Pre, On float64
	Done          bool // 복구함
}

func incidentView(inc *detpb.Incident, now time.Time) IncidentView {
	sev := strings.TrimPrefix(inc.GetSeverity().String(), "SEVERITY_")
	v := IncidentView{
		ID: inc.GetId(), Severity: sev, Class: classOf(sev), Icon: severityIcon(inc.GetSeverity()),
		Title: inc.GetTitle(), Target: inc.GetTarget(), Aff: strings.Join(inc.GetAffected(), " "),
		Started: hms(inc.GetStartedAt()), Recovered: hms(inc.GetRecoveredAt()),
	}
	v.Affected, v.MoreAffected, v.MoreTip = affectedTags(inc.GetAffected())
	started, detected, recovered := inc.GetStartedAt(), inc.GetDetectedAt(), inc.GetRecoveredAt()
	if started != nil && detected != nil {
		v.DetectDelay = "+" + dur(detected.AsTime().Sub(started.AsTime()))
	}
	if started != nil {
		end := now
		if recovered != nil {
			end = recovered.AsTime()
		}
		v.Elapsed = dur(end.Sub(started.AsTime()))
	}

	// 툴팁: 규칙과 정확한 시각(UTC)
	rule := strings.ToLower(strings.TrimPrefix(inc.GetRule().String(), "RULE_"))
	lines := []string{"규칙 " + rule + " · 대상 " + inc.GetTarget()}
	if started != nil {
		lines = append(lines, "발생 "+clock(started))
	}
	if detected != nil {
		lines = append(lines, "탐지 "+clock(detected)+" (발생 뒤 "+strings.TrimPrefix(v.DetectDelay, "+")+")")
	}
	if recovered != nil {
		lines = append(lines, "복구 "+clock(recovered)+" (지속 "+v.Elapsed+")")
	}
	v.Tip = strings.Join(lines, "\n")

	v.Evidence = evidenceView(inc.GetEvidence(), false)
	if inc.GetRecoveryEvidence() != nil {
		r := evidenceView(inc.GetRecoveryEvidence(), true)
		v.Evidence.Label, r.Label = "발생", "복구"
		v.Recovery = &r
	}
	for _, c := range inc.GetChanges() {
		s := strings.TrimPrefix(c.GetSeverity().String(), "SEVERITY_")
		v.Changes = append(v.Changes, ChangeView{
			At: hms(c.GetAt()), Severity: s, Class: classOf(s), Note: c.GetNote(), Tip: clock(c.GetAt()) + " · " + s + "\n" + c.GetNote(),
		})
	}
	return v
}

// affectedTags는 영향 대상을 태그로 바꾼다. 4개보다 많으면 3개만 보여 주고 나머지는 개수와 툴팁으로 넘긴다.
func affectedTags(aff []string) ([]AffectedTag, int, string) {
	var all []AffectedTag
	for _, a := range aff {
		all = append(all, tagOf(a))
	}
	if len(all) <= 4 {
		return all, 0, ""
	}
	lines := []string{"영향받는 나머지"}
	for _, t := range all[3:] {
		lines = append(lines, t.Name)
	}
	return all[:3], len(all) - 3, strings.Join(lines, "\n")
}

// tagOf는 장애 대상 이름(node:x, service:ns/x, path:a->b)을 짧은 태그로 바꾼다.
func tagOf(target string) AffectedTag {
	kind, name, _ := strings.Cut(target, ":")
	switch kind {
	case "node":
		return AffectedTag{Name: name, Node: true}
	case "service":
		if _, short, found := strings.Cut(name, "/"); found {
			name = short // 네임스페이스는 모두 같아서 뺀다
		}
		return AffectedTag{Name: name}
	case "path":
		return AffectedTag{Name: strings.Replace(name, "->", "→", 1)}
	}
	return AffectedTag{Name: target}
}

// evidenceView는 판정 근거를 화면 값으로 바꾼다. recovery이면 복구 근거로 보고 기준을 "< 기준"으로 적는다.
func evidenceView(e *detpb.Evidence, recovery bool) EvidenceView {
	if e == nil {
		return EvidenceView{}
	}
	unit := unitOf(e.GetMetric())
	v := EvidenceView{Note: e.GetNote()}
	op := "≥ "
	if recovery {
		op = "< "
	}
	switch {
	case e.Threshold != nil:
		v.Crit = op + fmt.Sprintf("%g", e.GetThreshold()) + unit
		if e.Required != nil {
			v.Crit += fmt.Sprintf(" · %d회", e.GetRequired())
		}
	case e.Required != nil:
		v.Crit = fmt.Sprintf("%d회 연속", e.GetRequired())
	}

	lines := []string{}
	if v.Note != "" {
		lines = append(lines, v.Note)
	}
	lines = append(lines, e.GetSource()+" · "+e.GetMetric())
	if v.Crit != "" {
		lines = append(lines, "기준 "+v.Crit)
	}
	v.Tip = strings.Join(lines, "\n")

	for _, s := range e.GetSamples() {
		v.Chips = append(v.Chips, chipOf(s, e, unit, recovery))
	}
	return v
}

// chipOf는 근거 샘플을 값 칩으로 바꾼다. 실패 결과는 bad, 발생 근거에서 기준 이상인 값은 over,
// 복구 근거에서 기준 미만인 값과 ok 결과는 ok다.
func chipOf(s *detpb.EvidenceSample, e *detpb.Evidence, unit string, recovery bool) Chip {
	var tip []string
	if at := s.GetObservedAt(); at != nil {
		tip = append(tip, clock(at))
	}
	if s.GetTarget() != "" {
		tip = append(tip, s.GetTarget())
	}
	c := Chip{Text: "-", Tip: strings.Join(tip, "\n")}
	res := s.GetResult()
	switch {
	case res != "" && res != "ok":
		c.Text, c.Class = res, "bad"
	case s.Value != nil:
		c.Text = valueText(s.GetValue(), unit)
		switch {
		case e.Threshold == nil && res == "ok":
			c.Class = "ok"
		case e.Threshold != nil && !recovery && s.GetValue() >= e.GetThreshold():
			c.Class = "over"
		case e.Threshold != nil && recovery && s.GetValue() < e.GetThreshold():
			c.Class = "ok"
		}
	case res == "ok":
		c.Text, c.Class = "ok", "ok"
	}
	return c
}

// unitOf는 근거 metric 이름으로 값 단위를 정한다(Detection Engine의 metric 이름 규칙: *_percent, *_ms, *_seconds).
func unitOf(metric string) string {
	switch {
	case strings.HasSuffix(metric, "_percent"):
		return "%"
	case strings.HasSuffix(metric, "_ms"), metric == "probe_result":
		return " ms" // 헬스체크 결과 샘플의 값은 지연(ms)이다
	case strings.HasSuffix(metric, "_seconds"):
		return "초"
	}
	return ""
}

func valueText(v float64, unit string) string {
	switch unit {
	case "%":
		return pct(v)
	case " ms":
		return ms(v)
	case "초":
		return fmt.Sprintf("%.0f초", v)
	}
	return fmt.Sprintf("%g", v)
}

// buildTimeline은 표시 범위와 겹치는 장애를 발생 순서대로 막대로 놓는다. 앞 막대와 겹치면 다음 줄로 내린다.
func buildTimeline(incs []*detpb.Incident, now time.Time, rng time.Duration) Timeline {
	start := now.Add(-rng)
	pos := func(t time.Time) float64 { return spanX(t, start, rng) / chartW * 100 }

	type item struct {
		inc                      *detpb.Incident
		started, detected, ended time.Time
	}
	var items []item
	for _, inc := range incs {
		if inc.GetStartedAt() == nil {
			continue
		}
		it := item{inc: inc, started: inc.GetStartedAt().AsTime(), ended: now}
		if r := inc.GetRecoveredAt(); r != nil {
			it.ended = r.AsTime()
		}
		if it.ended.Before(start) || it.started.After(now) {
			continue // 범위 밖
		}
		// 탐지 시각이 없으면 발생 시각으로 보고, 발생~복구 사이로 맞춘다.
		it.detected = it.started
		if d := inc.GetDetectedAt(); d != nil {
			it.detected = d.AsTime()
		}
		it.detected = minTime(maxTime(it.detected, it.started), it.ended)
		items = append(items, it)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].started.Before(items[j].started) })

	var tl Timeline
	var laneEnd []time.Time // 줄마다 마지막 막대가 끝나는 시각
	for _, it := range items {
		lane := -1
		for k, end := range laneEnd {
			if !end.After(it.started) {
				lane = k
				break
			}
		}
		if lane < 0 {
			lane = len(laneEnd)
			laneEnd = append(laneEnd, it.ended)
		}
		laneEnd[lane] = it.ended

		inc := it.inc
		sev := strings.TrimPrefix(inc.GetSeverity().String(), "SEVERITY_")
		state := " · 진행 중"
		if inc.GetRecoveredAt() != nil {
			state = " · 복구 " + hms(inc.GetRecoveredAt())
		}
		left, mid := pos(it.started), pos(it.detected)
		tl.Bars = append(tl.Bars, TimelineBar{
			ID: inc.GetId(), Label: tagOf(inc.GetTarget()).Name, Class: severityName(inc.GetSeverity()),
			Tip:  fmt.Sprintf("%s\n%s #%d\n발생 %s · 탐지 %s%s", inc.GetTitle(), sev, inc.GetId(), hms(inc.GetStartedAt()), hms(timestamppb.New(it.detected)), state),
			Aff:  strings.Join(inc.GetAffected(), " "),
			Lane: lane, Left: left, Pre: mid - left, On: pos(it.ended) - mid, Done: inc.GetRecoveredAt() != nil,
		})
	}
	tl.Lanes = len(laneEnd)
	return tl
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
