package dashboard

import (
	"fmt"
	"strings"
)

// 작은 그래프의 크기(SVG viewBox 단위). 템플릿의 viewBox와 같은 값이다.
const (
	chartWidth  = 200.0
	chartHeight = 48.0
)

// Point는 SVG 좌표 하나다.
type Point struct{ X, Y float64 }

// Chart는 SVG 그래프 하나를 그리는 데 필요한 값이다. 좌표는 viewBox 단위이고, 세로는 위가 0이다.
type Chart struct {
	Lines     []string // <polyline points="...">에 넣을 값. 값이 이어진 점마다 하나
	Dots      []Point  // 앞뒤가 비어 혼자 남은 점. 선으로 그릴 수 없어 점으로 그린다
	Empty     bool     // 값이 있는 점이 하나도 없음
	Max       float64  // 세로축 최댓값
	HasLine   bool     // 기준선이 있음
	LineY     float64  // 기준선의 y 좌표
	Threshold float64  // 기준값(기준선 옆에 적는 값)
}

// newChart는 그래프 점을 SVG 좌표로 바꾼다.
// fixedMax가 0보다 크면 세로축을 0~fixedMax로 고정한다(사용률). 0이면 데이터 최댓값과 기준값 중 큰 값까지 그린다(응답 지연).
// 기준값까지 넣는 이유는 값이 작을 때도 기준선이 그래프 안에 보이게 하기 위해서다.
func newChart(s Series, fixedMax float64, threshold *float64) Chart {
	c := Chart{Max: fixedMax, Empty: true}
	if c.Max <= 0 {
		for _, v := range s {
			if v != nil && *v > c.Max {
				c.Max = *v
			}
		}
		if threshold != nil && *threshold > c.Max {
			c.Max = *threshold
		}
		if c.Max <= 0 {
			c.Max = 1 // 0으로 나누지 않게 한다
		}
	}
	if threshold != nil {
		c.HasLine, c.Threshold, c.LineY = true, *threshold, c.y(*threshold)
	}

	// 값이 이어진 점을 한 조각으로 모은다. 빈 점을 만나면 조각을 끝낸다.
	var run []Point
	flush := func() {
		switch len(run) {
		case 0:
		case 1:
			c.Dots = append(c.Dots, run[0])
		default:
			parts := make([]string, len(run))
			for i, p := range run {
				parts[i] = fmt.Sprintf("%.1f,%.1f", p.X, p.Y)
			}
			c.Lines = append(c.Lines, strings.Join(parts, " "))
		}
		run = nil
	}
	for i, v := range s {
		if v == nil {
			flush()
			continue
		}
		c.Empty = false
		// 점은 구간의 가운데에 놓는다.
		x := (float64(i) + 0.5) / float64(len(s)) * chartWidth
		run = append(run, Point{X: x, Y: c.y(*v)})
	}
	flush()
	return c
}

// y는 값을 세로 좌표로 바꾼다. 0~Max 밖의 값은 아래·위 끝에 붙인다.
func (c Chart) y(v float64) float64 {
	v = min(max(v, 0), c.Max)
	return chartHeight - v/c.Max*chartHeight
}
