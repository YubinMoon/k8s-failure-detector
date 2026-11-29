package dashboard

import (
	"math"
	"reflect"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestNiceStepAndCeil(t *testing.T) {
	for v, want := range map[float64]float64{75: 50, 100: 100, 25: 20, 50: 50, 9: 5} {
		if got := niceStep(v); got != want {
			t.Errorf("niceStep(%v) = %v, 기대 %v", v, got, want)
		}
	}
	for v, want := range map[float64]float64{120: 150, 189: 200, 50: 50, 52.5: 55, 9.45: 9.5} {
		if got := niceCeil(v); !near(got, want) {
			t.Errorf("niceCeil(%v) = %v, 기대 %v", v, got, want)
		}
	}
}

// 그래프 크기는 600×200이다. 점 i는 구간 가운데((i+0.5)/n × 폭)에 놓고, 세로는 위가 0이다.
// 값이 없는 점에서 선을 끊고, 혼자 남은 점은 짧은 가로 선으로 그린다.
func TestNewTrendLines(t *testing.T) {
	c := newTrend([]lineInput{
		{ID: "shop/a", Name: "a", Color: 1, Values: Series{f64(10), f64(20), nil, f64(30)}},
		{ID: "shop/b", Name: "b", Color: 2, Values: Series{nil, nil, nil, nil}},
	}, 100, 0, f64(80))
	if c.Max != 100 || !c.HasLine || !near(c.LineY, 40) {
		t.Errorf("축 = %v, 기준선 %v %v", c.Max, c.HasLine, c.LineY)
	}
	wantTicks := []AxisTick{{Pos: 100, Label: "0"}, {Pos: 50, Label: "50"}, {Pos: 0, Label: "100"}}
	if !reflect.DeepEqual(c.YTicks, wantTicks) {
		t.Errorf("세로 눈금 = %v, 기대 %v", c.YTicks, wantTicks)
	}
	a := c.Lines[0]
	if want := []string{"75.0,180.0 225.0,160.0", "523.5,140.0 526.5,140.0"}; !reflect.DeepEqual(a.Points, want) {
		t.Errorf("a 선 = %v, 기대 %v", a.Points, want)
	}
	if a.Values != "10.00,20.00,,30.00" || a.Color != 1 || a.ID != "shop/a" {
		t.Errorf("a = %+v", a)
	}
	if b := c.Lines[1]; len(b.Points) != 0 || b.Values != ",,," {
		t.Errorf("빈 b = %+v", b)
	}
	// 2번 구간은 모든 서비스 값이 없다(수집 없음).
	if want := []Span{{X: 300, W: 150}}; !reflect.DeepEqual(c.Gaps, want) || len(c.Fails) != 0 {
		t.Errorf("수집 없음 = %v, 실패 = %v", c.Gaps, c.Fails)
	}
}

// 헬스체크가 실패한 구간은 위쪽에 표시하고, 수집 없음으로 보지 않는다. 이어진 구간은 하나로 합친다.
func TestNewTrendFails(t *testing.T) {
	c := newTrend([]lineInput{
		{ID: "shop/a", Values: Series{f64(1), nil, nil, nil}, Fails: []string{"", "timeout", "refused", ""}},
	}, 100, 0, nil)
	if want := []Span{{X: 150, W: 300}}; !reflect.DeepEqual(c.Fails, want) {
		t.Errorf("실패 = %v, 기대 %v", c.Fails, want)
	}
	if want := []Span{{X: 450, W: 150}}; !reflect.DeepEqual(c.Gaps, want) {
		t.Errorf("수집 없음 = %v, 기대 %v", c.Gaps, want)
	}
	if c.HasLine {
		t.Error("기준값이 없는데 기준선이 있다")
	}
}

// 세로축을 고정하지 않으면 데이터 최댓값(5% 여유), 최소 상한, 기준값의 1.2배 중 큰 값을 깔끔한 수로 올린다.
func TestNewTrendAutoMax(t *testing.T) {
	tests := []struct {
		name      string
		values    Series
		minMax    float64
		threshold *float64
		want      float64
		ticks     []string
	}{
		{"기준선이 보이게", Series{f64(3), f64(30)}, 0, f64(100), 150, []string{"0", "50", "100", "150"}},
		{"데이터가 큼", Series{f64(180)}, 50, nil, 200, []string{"0", "100", "200"}},
		{"작은 값은 최소 상한", Series{f64(9)}, 50, nil, 50, []string{"0", "20", "40"}},
		{"빈 그래프", Series{nil}, 50, nil, 50, []string{"0", "20", "40"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTrend([]lineInput{{Values: tt.values}}, 0, tt.minMax, tt.threshold)
			var labels []string
			for _, k := range c.YTicks {
				labels = append(labels, k.Label)
			}
			if c.Max != tt.want || !reflect.DeepEqual(labels, tt.ticks) {
				t.Errorf("상한 = %v, 눈금 %v, 기대 %v, %v", c.Max, labels, tt.want, tt.ticks)
			}
		})
	}
}

// 시각을 그래프의 가로 좌표로 바꾼다. 범위 밖은 양 끝에 붙인다.
func TestSpanX(t *testing.T) {
	for sec, want := range map[int]float64{-10: 0, 0: 0, 30: 300, 60: 600, 90: 600} {
		if got := spanX(at(sec), at(0), time.Minute); !near(got, want) {
			t.Errorf("spanX(%d초) = %v, 기대 %v", sec, got, want)
		}
	}
}
