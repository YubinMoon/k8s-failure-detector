package dashboard

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// 추이 그래프의 크기(SVG viewBox 단위). 템플릿은 preserveAspectRatio="none"으로 칸 크기에 맞게 늘린다.
// 선 굵기는 CSS의 vector-effect: non-scaling-stroke로 늘어나지 않게 한다.
const (
	chartW = 600.0
	chartH = 200.0
)

// AxisTick은 축 눈금 하나다. Pos는 칸 크기 대비 %이고, 세로 눈금은 위에서부터, 가로 눈금은 왼쪽부터 잰다.
type AxisTick struct {
	Pos   float64
	Label string
}

// Span은 그래프의 가로 구간 하나다(viewBox x 좌표와 폭). Class는 장애 구간의 심각도(warning, critical)다.
type Span struct {
	X, W  float64
	Class string
}

// TrendLine은 서비스 하나의 선이다.
type TrendLine struct {
	ID, Name string
	Color    int      // 서비스 색 번호(1~12). 세 그래프와 범례에서 같은 번호를 쓴다
	Points   []string // <polyline points="...">에 넣을 값. 값이 이어진 구간마다 하나
	Values   string   // 구간별 값을 쉼표로 이은 글자. 마우스 툴팁(JavaScript)이 읽는다. 값이 없으면 빈칸
	Results  string   // 구간별 헬스체크 실패 결과를 쉼표로 이은 글자(응답 지연 그래프만). 실패가 없으면 빈칸
}

// TrendChart는 서비스 전체를 한 번에 그리는 추이 그래프 하나다.
type TrendChart struct {
	Kind, Title, Note string // Kind는 툴팁이 값 단위를 고르는 이름(lat, cpu, mem)
	Max               float64
	YTicks            []AxisTick
	HasLine           bool    // 기준선이 있음
	LineY             float64 // 기준선의 y 좌표
	Lines             []TrendLine
	Gaps              []Span // 모든 서비스의 값이 없는 구간(수집 없음, 빗금)
	Fails             []Span // 헬스체크가 실패한 구간(위쪽 빨간 표시)
	Shades            []Span // 이 그래프 규칙의 장애 구간(옅은 배경)
}

// lineInput은 newTrend에 넘기는 서비스 하나의 값이다. Fails는 구간별 헬스체크 실패 결과이고, 없으면 nil이다.
type lineInput struct {
	ID, Name string
	Color    int
	Values   Series
	Fails    []string
}

// newTrend는 서비스별 그래프 점을 SVG 좌표로 바꾼다.
// fixedMax가 0보다 크면 세로축을 0~fixedMax로 고정한다(사용률).
// 0이면 데이터 최댓값(5% 여유), minMax, 기준값의 1.2배 중 큰 값을 깔끔한 수로 올린다(응답 지연, 메모리).
// 기준값을 넣는 이유는 값이 작을 때도 기준선이 그래프 안에 보이게 하기 위해서다.
func newTrend(lines []lineInput, fixedMax, minMax float64, threshold *float64) TrendChart {
	c := TrendChart{Max: fixedMax}
	if c.Max <= 0 {
		top := minMax
		for _, l := range lines {
			for _, v := range l.Values {
				if v != nil {
					top = max(top, *v*1.05)
				}
			}
		}
		if threshold != nil {
			top = max(top, *threshold*1.2)
		}
		c.Max = niceCeil(max(top, 1)) // 0으로 나누지 않게 한다
	}
	step := niceStep(c.Max / 2)
	for v := 0.0; v <= c.Max+1e-9; v += step {
		c.YTicks = append(c.YTicks, AxisTick{Pos: 100 - v/c.Max*100, Label: strconv.FormatFloat(v, 'f', -1, 64)})
	}
	if threshold != nil {
		c.HasLine, c.LineY = true, c.y(*threshold)
	}

	n := 0
	if len(lines) > 0 {
		n = len(lines[0].Values)
	}
	empty := make([]bool, n)  // 모든 서비스의 값이 없는 구간
	failed := make([]bool, n) // 어느 서비스든 헬스체크가 실패한 구간
	for i := range empty {
		empty[i] = true
	}
	for _, l := range lines {
		c.Lines = append(c.Lines, c.line(l))
		for i, v := range l.Values {
			if v != nil {
				empty[i] = false
			}
			if i < len(l.Fails) && l.Fails[i] != "" {
				failed[i] = true
			}
		}
	}
	for i := range empty {
		empty[i] = empty[i] && !failed[i] // 실패도 관측 결과이므로 수집 없음이 아니다
	}
	c.Gaps, c.Fails = spans(empty), spans(failed)
	return c
}

// line은 서비스 하나의 점을 선 조각으로 바꾼다. 빈 점에서 선을 끊고, 혼자 남은 점은 짧은 가로 선으로 그린다.
func (c TrendChart) line(l lineInput) TrendLine {
	out := TrendLine{ID: l.ID, Name: l.Name, Color: l.Color}
	n := float64(len(l.Values))
	values := make([]string, len(l.Values))
	var run []string
	var lone string // 조각에 점이 하나뿐일 때 쓸 짧은 선
	flush := func() {
		switch len(run) {
		case 0:
		case 1:
			out.Points = append(out.Points, lone)
		default:
			out.Points = append(out.Points, strings.Join(run, " "))
		}
		run = nil
	}
	for i, v := range l.Values {
		if v == nil {
			flush()
			continue
		}
		values[i] = fmt.Sprintf("%.2f", *v)
		x, y := (float64(i)+0.5)/n*chartW, c.y(*v) // 점은 구간의 가운데에 놓는다
		run = append(run, fmt.Sprintf("%.1f,%.1f", x, y))
		lone = fmt.Sprintf("%.1f,%.1f %.1f,%.1f", x-1.5, y, x+1.5, y)
	}
	flush()
	out.Values = strings.Join(values, ",")
	out.Results = strings.Join(l.Fails, ",")
	return out
}

// y는 값을 세로 좌표로 바꾼다. 0~Max 밖의 값은 아래·위 끝에 붙인다.
func (c TrendChart) y(v float64) float64 {
	v = min(max(v, 0), c.Max)
	return chartH - v/c.Max*chartH
}

// spans는 true인 구간을 이어 붙여 가로 구간 목록으로 만든다.
func spans(marks []bool) []Span {
	var out []Span
	w := chartW / float64(len(marks))
	for i := 0; i < len(marks); {
		if !marks[i] {
			i++
			continue
		}
		j := i
		for j < len(marks) && marks[j] {
			j++
		}
		out = append(out, Span{X: float64(i) * w, W: float64(j-i) * w})
		i = j
	}
	return out
}

// spanX는 시각을 그래프의 가로 좌표로 바꾼다. 범위 밖은 양 끝에 붙인다.
func spanX(t, start time.Time, rng time.Duration) float64 {
	return min(max(float64(t.Sub(start))/float64(rng), 0), 1) * chartW
}

// niceStep은 v 이하에서 가장 큰 1·2·5×10^k 값이다(축 눈금 간격).
func niceStep(v float64) float64 {
	mag := math.Pow(10, math.Floor(math.Log10(v)))
	for _, m := range []float64{5, 2, 1} {
		if m*mag <= v+1e-9 {
			return m * mag
		}
	}
	return mag
}

// niceCeil은 v를 자릿수의 절반 단위로 올린다(예: 120 → 150, 189 → 200).
func niceCeil(v float64) float64 {
	step := math.Pow(10, math.Floor(math.Log10(v))) / 2
	return math.Ceil(v/step-1e-9) * step
}
