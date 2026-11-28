package dashboard

import (
	"math"
	"reflect"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

// 그래프 크기는 200×48이다. 점 i는 구간 가운데((i+0.5)/n × 폭)에 놓고, 세로는 위가 0이다.
func TestNewChartCoordinates(t *testing.T) {
	c := newChart(Series{f64(0), f64(50), f64(100)}, 100, nil)
	want := []string{"33.3,48.0 100.0,24.0 166.7,0.0"}
	if !reflect.DeepEqual(c.Lines, want) || len(c.Dots) != 0 || c.Empty || c.HasLine {
		t.Errorf("그래프 = %+v, 기대 선 %v", c, want)
	}
	// 고정 세로축을 넘는 값은 맨 위에 그린다.
	if c := newChart(Series{f64(150), f64(150)}, 100, nil); c.Lines[0] != "50.0,0.0 150.0,0.0" {
		t.Errorf("축을 넘는 값 = %v", c.Lines)
	}
}

// 값이 없는 점에서 선을 끊고, 앞뒤가 비어 혼자 남은 점은 점으로 그린다.
func TestNewChartGaps(t *testing.T) {
	c := newChart(Series{f64(10), f64(20), nil, f64(30), nil, f64(40), f64(50), nil}, 100, nil)
	if len(c.Lines) != 2 || len(c.Dots) != 1 {
		t.Fatalf("선 %d개, 점 %d개, 기대 2개, 1개: %+v", len(c.Lines), len(c.Dots), c)
	}
	if d := c.Dots[0]; !near(d.X, 87.5) || !near(d.Y, 48-0.3*48) {
		t.Errorf("혼자 있는 점 = %+v", d)
	}
	if c := newChart(Series{nil, nil}, 100, nil); !c.Empty || len(c.Lines) != 0 || len(c.Dots) != 0 {
		t.Errorf("빈 그래프 = %+v", c)
	}
}

func TestNewChartThreshold(t *testing.T) {
	c := newChart(Series{f64(10)}, 100, f64(80))
	if !c.HasLine || !near(c.LineY, 48-0.8*48) || c.Threshold != 80 {
		t.Errorf("기준선 = %+v", c)
	}
}

// 세로축을 고정하지 않으면 데이터 최댓값과 기준값 중 큰 값까지 그린다.
func TestNewChartAutoMax(t *testing.T) {
	tests := []struct {
		name      string
		values    Series
		threshold *float64
		want      float64
	}{
		{"기준값이 데이터보다 큼", Series{f64(3), f64(30)}, f64(100), 100},
		{"데이터가 기준값보다 큼", Series{f64(250), nil}, f64(100), 250},
		{"기준값 없음", Series{f64(12)}, nil, 12},
		{"값이 모두 0이고 기준값 없음", Series{f64(0)}, nil, 1},
		{"빈 그래프", Series{nil}, nil, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if c := newChart(tt.values, 0, tt.threshold); c.Max != tt.want {
				t.Errorf("세로축 최댓값 = %v, 기대 %v", c.Max, tt.want)
			}
		})
	}
}
