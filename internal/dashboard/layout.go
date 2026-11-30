package dashboard

import (
	"fmt"
	"math"
	"sort"
)

// 서비스 토폴로지 배치: 칸의 열을 정하고, 칸 위치와 선 경로를 SVG 좌표(px)로 계산한다.

// 칸 크기와 간격은 5열(Online Boutique 규모) 지도가 1440px 화면에 가로 스크롤 없이 들어가게 정했다(폭 1280px).
// 열이 더 많아 화면보다 넓으면 브라우저가 SVG를 화면 폭에 맞춰 줄인다(viewBox).
const (
	boxW, boxH = 160, 56 // 서비스 칸 크기
	colGap     = 110     // 열 사이 간격. 선과 라벨이 이곳을 지난다(라벨은 가장 긴 것이 약 90px)
	rowGap     = 16      // 열 안에서 칸 사이 간격
	mapPad     = 20      // 지도 가장자리 여백
)

// 칸 첫 줄(이름)의 글자 위치. 상태 아이콘이 있으면 아이콘 오른쪽에서 시작한다.
const (
	nameX, nameXIcon = 12, 28
	maxNameRunes     = 26 // 이보다 긴 이름은 줄인다(…)
)

// nameRoom은 칸 첫 줄에 이름이 쓸 수 있는 폭(px)이다. 오른쪽에 8px 여백을 둔다.
func nameRoom(icon bool) int {
	if icon {
		return boxW - nameXIcon - 8
	}
	return boxW - nameX - 8
}

// nameWidth는 이름 폭의 어림값(px)이다. 12px 글꼴 기준으로 영문·숫자·기호는 6.5px, 한글 등은 12px로 센다.
func nameWidth(s string) int {
	half := 0 // 0.5px 단위
	for _, r := range s {
		if r < 128 {
			half += 13
		} else {
			half += 24
		}
	}
	return (half + 1) / 2
}

// fitName은 칸에 적을 이름과 글자 폭을 좁힐 길이(SVG textLength, px)를 정한다. 좁히지 않으면 0이다.
// 이름이 칸보다 넓으면 글자 사이와 글자 폭을 조금 좁혀 칸 폭에 맞춘다(잘라 버리면 비슷한 이름을 구분하기 어렵다).
// maxNameRunes보다 긴 이름은 먼저 줄여, 좁히는 정도가 지나치지 않게 한다. 전체 이름은 툴팁에 있다.
func fitName(name string, icon bool) (string, int) {
	if r := []rune(name); len(r) > maxNameRunes {
		name = string(r[:maxNameRunes-1]) + "…"
	}
	if room := nameRoom(icon); nameWidth(name) > room {
		return name, room
	}
	return name, 0
}

// layoutColumns는 칸마다 열 번호를 정한다. ids는 이름순이어야 한다.
// 들어오는 선이 없는 칸을 0열에 두고, 나머지는 그 칸들에서 가장 긴 경로의 길이를 열로 쓴다.
// 호출이 순환하면 지금 따라가는 경로에 이미 있는 칸은 다시 따라가지 않아 끊는다.
// 자기 자신으로 가는 선은 배치에 쓰지 않는다.
func layoutColumns(ids []string, edges []edgeKey) map[string]int {
	next := map[string][]string{}
	hasIn := map[string]bool{}
	for _, e := range edges {
		if e.From == e.To {
			continue
		}
		next[e.From] = append(next[e.From], e.To)
		hasIn[e.To] = true
	}

	col := map[string]int{}
	onPath := map[string]bool{}
	var visit func(id string, depth int)
	visit = func(id string, depth int) {
		if d, done := col[id]; done && d >= depth {
			return // 이미 같거나 더 긴 경로로 왔다
		}
		col[id] = depth
		onPath[id] = true
		for _, n := range next[id] {
			if !onPath[n] {
				visit(n, depth+1)
			}
		}
		onPath[id] = false
	}
	for _, id := range ids {
		if !hasIn[id] {
			visit(id, 0)
		}
	}
	// 순환으로만 이어진 칸들(들어오는 선이 없는 칸에서 닿지 않음): 이름이 앞선 칸부터 0열로 두고 따라간다.
	for _, id := range ids {
		if _, done := col[id]; !done {
			visit(id, 0)
		}
	}
	return col
}

// point는 SVG 좌표의 점이다.
type point struct{ X, Y int }

// curve는 선 하나의 3차 베지어 곡선(시작점, 조절점 두 개, 끝점)이다.
type curve [4]point

// path는 SVG path의 d 값이다.
func (c curve) path() string {
	return fmt.Sprintf("M%d %d C%d %d %d %d %d %d", c[0].X, c[0].Y, c[1].X, c[1].Y, c[2].X, c[2].Y, c[3].X, c[3].Y)
}

// at은 곡선 위 t(0~1) 위치의 점이다(베지어 공식).
func (c curve) at(t float64) (x, y float64) {
	u := 1 - t
	w := [4]float64{u * u * u, 3 * u * u * t, 3 * u * t * t, t * t * t}
	for i, p := range c {
		x += w[i] * float64(p.X)
		y += w[i] * float64(p.Y)
	}
	return x, y
}

// nearX는 곡선 위에서 가로 위치가 wantX에 가장 가까운 점이다. t를 0.02 간격으로 훑어 찾는다.
func (c curve) nearX(wantX float64) point {
	var best point
	bestD := math.Inf(1)
	for i := 0; i <= 50; i++ {
		x, y := c.at(float64(i) / 50)
		if d := math.Abs(x - wantX); d < bestD {
			best, bestD = point{int(math.Round(x)), int(math.Round(y))}, d
		}
	}
	return best
}

// edgeCurve는 선의 곡선과 라벨 위치를 정한다. 화살표는 곡선 끝(받는 칸의 테두리)에 붙는다.
//   - 앞으로 가는 선: 보내는 칸 오른쪽 가운데 → 받는 칸 왼쪽 가운데
//   - 거꾸로 가는 선(순환): 보내는 칸 왼쪽 → 받는 칸 오른쪽. 반대 방향 선과 겹치지 않게 10px 아래로 둔다
//   - 같은 열: 두 칸의 오른쪽을 바깥으로 돌아 잇는다
//   - 자기 자신: 칸 오른쪽 위에 작은 고리를 그린다
//
// 라벨은 받는 칸 바로 앞의 열 사이에 놓는다. 여러 열을 건너는 선의 라벨이 중간 열 칸에 가리지 않게 하기 위해서다.
func edgeCurve(from, to TopoBox, fromCol, toCol int) (curve, point) {
	var c curve
	switch {
	case from.ID == to.ID:
		x, y := from.X+boxW, from.Y
		c = curve{{x - 40, y}, {x - 40, y - 34}, {x + 30, y - 10}, {x, y + 14}}
		lx, ly := c.at(0.5)
		return c, point{int(math.Round(lx)), int(math.Round(ly)) - 6}
	case toCol > fromCol:
		x1, y1, x2, y2 := from.X+boxW, from.Y+boxH/2, to.X, to.Y+boxH/2
		dx := (x2 - x1) / 2
		c = curve{{x1, y1}, {x1 + dx, y1}, {x2 - dx, y2}, {x2, y2}}
		return c, c.nearX(float64(x2 - colGap/2))
	case toCol < fromCol:
		x1, y1, x2, y2 := from.X, from.Y+boxH/2+10, to.X+boxW, to.Y+boxH/2+10
		dx := (x1 - x2) / 2
		c = curve{{x1, y1}, {x1 - dx, y1}, {x2 + dx, y2}, {x2, y2}}
		return c, c.nearX(float64(x2 + colGap/2))
	default:
		x1, y1, x2, y2 := from.X+boxW, from.Y+boxH/2, to.X+boxW, to.Y+boxH/2
		bulge := 40 + abs(y2-y1)/4
		c = curve{{x1, y1}, {x1 + bulge, y1}, {x2 + bulge, y2}, {x2, y2}}
		lx, ly := c.at(0.5)
		return c, point{int(math.Round(lx)), int(math.Round(ly))}
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// labelH는 선 라벨 한 줄의 높이(px)다. 11px 글꼴의 실제 높이(약 15~16px)보다 작으면 밀어 띄운 라벨끼리 조금 겹친다.
const labelH = 16

// labelWidth는 라벨 폭의 어림값(px)이다. 11px 고정폭 글꼴 기준으로 영문·숫자·기호는 7px, 한글은 11px로 센다.
func labelWidth(s string) int {
	w := 0
	for _, r := range s {
		if r < 128 {
			w += 7
		} else {
			w += 11
		}
	}
	return w
}

// labelsOverlap은 두 라벨(가운데 정렬)이 화면에서 겹치는지 본다.
func labelsOverlap(a, b TopoEdge) bool {
	return abs(a.LX-b.LX)*2 < labelWidth(a.Label)+labelWidth(b.Label) && abs(a.LY-b.LY) < labelH
}

// spreadLabels는 겹치는 선 라벨을 아래로 밀어 띄운다. 라벨은 받는 칸 앞의 열 사이에 모이므로 서로 겹치기 쉽다.
// 위에 있는 라벨부터 놓고, 이미 놓은 라벨과 겹치면 그 라벨 바로 아래로 옮긴 뒤 다시 확인한다(옮길 때마다 아래로만 가므로 끝난다).
// 라벨이 선에서 조금 떨어질 수 있지만, 라벨에 마우스를 올리면 그 선을 강조하므로 어느 선의 값인지 알 수 있다.
func spreadLabels(edges []TopoEdge) {
	var order []int
	for i, e := range edges {
		if e.Label != "" {
			order = append(order, i)
		}
	}
	sort.SliceStable(order, func(a, b int) bool {
		ea, eb := edges[order[a]], edges[order[b]]
		if ea.LY != eb.LY {
			return ea.LY < eb.LY
		}
		return ea.LX < eb.LX
	})
	var placed []int
	for _, i := range order {
		for moved := true; moved; {
			moved = false
			for _, j := range placed {
				if labelsOverlap(edges[i], edges[j]) {
					edges[i].LY = edges[j].LY + labelH
					moved = true
				}
			}
		}
		placed = append(placed, i)
	}
}
