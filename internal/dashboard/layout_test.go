package dashboard

import (
	"fmt"
	"strings"
	"testing"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// 열: 들어오는 선이 없는 칸은 0열, 나머지는 그 칸들에서 가장 긴 경로의 길이다. 순환은 끊는다.
func TestLayoutColumns(t *testing.T) {
	tests := []struct {
		name  string
		ids   []string
		edges []edgeKey
		want  map[string]int
	}{
		{"가장 긴 경로", []string{"a", "b", "c"}, []edgeKey{{"a", "b"}, {"b", "c"}, {"a", "c"}},
			map[string]int{"a": 0, "b": 1, "c": 2}},
		{"순환은 끊는다", []string{"a", "b", "c"}, []edgeKey{{"a", "b"}, {"b", "c"}, {"c", "b"}},
			map[string]int{"a": 0, "b": 1, "c": 2}},
		// 들어오는 선이 없는 칸이 없으면 이름이 앞선 칸부터 0열로 둔다.
		{"순환만 있음", []string{"x", "y"}, []edgeKey{{"x", "y"}, {"y", "x"}}, map[string]int{"x": 0, "y": 1}},
		{"자기 자신으로 가는 선과 선 없는 칸", []string{"i", "s"}, []edgeKey{{"s", "s"}}, map[string]int{"i": 0, "s": 0}},
		{"외부 칸도 같은 규칙", []string{"a", "b", "ext:10.1.1.1:443"}, []edgeKey{{"a", "b"}, {"b", "ext:10.1.1.1:443"}},
			map[string]int{"a": 0, "b": 1, "ext:10.1.1.1:443": 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := layoutColumns(tt.ids, tt.edges)
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("열 = %v, 기대 %v", got, tt.want)
			}
		})
	}
}

// 칸 위치: 열마다 가로로 늘어놓고, 열 안은 이름순, 칸이 적은 열은 세로 가운데에 둔다.
// 선은 보내는 칸의 오른쪽 가운데에서 받는 칸의 왼쪽 가운데로 가고, 거꾸로 가는 선은 왼쪽에서 나간다.
func TestBuildTopologyPositions(t *testing.T) {
	st := &detpb.State{GeneratedAt: tsAt(58)}
	rows := &detpb.QueryConnectionsResponse{Reports: []*detpb.ConnectionReportRow{{ObservedAt: tsAt(55), Node: "node-a"}}}
	for _, c := range [][2]string{{"front", "shop/cart"}, {"front", "shop/ad"}, {"cart", "shop/redis"}, {"redis", "shop/cart"}} {
		rows.Connections = append(rows.Connections, crow(55, c[0]+"-1", c[0], "10.96.0.1:80", c[1], 1, 0, 0, f64(1)))
	}
	p := buildTopology(topoInputOf(st, rows))
	front, ad, cart, redis := boxByID(t, p.Boxes, "shop/front"), boxByID(t, p.Boxes, "shop/ad"), boxByID(t, p.Boxes, "shop/cart"), boxByID(t, p.Boxes, "shop/redis")
	col := func(i int) int { return mapPad + i*(boxW+colGap) }
	if front.X != col(0) || ad.X != col(1) || cart.X != col(1) || redis.X != col(2) {
		t.Errorf("가로 위치 = front %d, ad %d, cart %d, redis %d", front.X, ad.X, cart.X, redis.X)
	}
	if ad.Y != mapPad || cart.Y != mapPad+boxH+rowGap || front.Y != (ad.Y+cart.Y)/2 || redis.Y != front.Y {
		t.Errorf("세로 위치 = front %d, ad %d, cart %d, redis %d", front.Y, ad.Y, cart.Y, redis.Y)
	}
	if p.Width != 2*mapPad+3*boxW+2*colGap || p.Height != 2*mapPad+2*boxH+rowGap || p.BoxW != boxW || p.BoxH != boxH {
		t.Errorf("지도 크기 = %d×%d, 칸 %d×%d", p.Width, p.Height, p.BoxW, p.BoxH)
	}
	for _, e := range p.Edges {
		switch e.From + " " + e.To {
		case "shop/front shop/cart":
			start := fmt.Sprintf("M%d %d C", front.X+boxW, front.Y+boxH/2)
			end := fmt.Sprintf(" %d %d", cart.X, cart.Y+boxH/2)
			if !strings.HasPrefix(e.Path, start) || !strings.HasSuffix(e.Path, end) {
				t.Errorf("front → cart 경로 = %q, 기대 %q...%q", e.Path, start, end)
			}
		case "shop/redis shop/cart":
			if start := fmt.Sprintf("M%d ", redis.X); !strings.HasPrefix(e.Path, start) {
				t.Errorf("거꾸로 가는 선 경로 = %q, 기대 %q...", e.Path, start)
			}
		}
	}
}

// 같은 열 사이에 모인 라벨이 겹치면 아래로 밀어 띄운다. 가로로 떨어진 라벨은 그대로 둔다.
func TestSpreadLabels(t *testing.T) {
	edges := []TopoEdge{
		{Label: "0.8 ms", LX: 100, LY: 50},
		{Label: "연결 실패", LX: 104, LY: 48},  // 위 라벨과 겹친다
		{Label: "151 ms", LX: 102, LY: 60}, // 밀린 라벨과 다시 겹친다
		{Label: "3.2 ms", LX: 400, LY: 50}, // 다른 열 사이
		{Label: "", LX: 100, LY: 50},       // 라벨 없음
	}
	spreadLabels(edges)
	got := []int{edges[0].LY, edges[1].LY, edges[2].LY, edges[3].LY, edges[4].LY}
	// 위에서부터 48 → 64 → 80. 줄 간격 16px은 11px 고정폭 글꼴 라벨의 실제 높이(브라우저에서 잰 값)다.
	want := []int{64, 48, 80, 50, 50}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("라벨 세로 위치 = %v, 기대 %v", got, want)
	}
}

// 칸 이름: 칸에 들어가면 그대로 쓰고, 넘치면 글자 폭을 좁혀(textLength) 칸 폭에 맞춘다.
// 아주 긴 이름은 maxNameRunes 글자로 줄인 뒤 좁힌다. 전체 이름은 툴팁에 있다.
func TestFitName(t *testing.T) {
	tests := []struct {
		name, text string
		icon       bool
		squeeze    bool
	}{
		{"cartservice", "cartservice", true, false},
		{"productcatalogservice", "productcatalogservice", true, true},
		{"shoppingassistantservice", "shoppingassistantservice", true, true},
		{"a-very-long-service-name-for-batch-jobs", "a-very-long-service-name-…", false, true}, // 26글자
	}
	for _, tt := range tests {
		text, width := fitName(tt.name, tt.icon)
		if text != tt.text || (width > 0) != tt.squeeze || (tt.squeeze && width != nameRoom(tt.icon)) {
			t.Errorf("fitName(%q) = %q, %d", tt.name, text, width)
		}
	}
	// 아이콘이 없는 칸(외부 주소, 감시 대상 아님)은 이름 자리가 아이콘 폭만큼 넓다.
	if nameRoom(false) <= nameRoom(true) {
		t.Errorf("이름 자리 = 아이콘 없음 %d, 있음 %d", nameRoom(false), nameRoom(true))
	}
}

// 5열 지도(Online Boutique 규모)는 1440px 화면에서 가로 스크롤 없이 들어간다.
// 화면 여백(페이지 좌우 16px, 패널 테두리·안쪽 여백)을 빼면 지도 자리는 약 1390px이다.
func TestMapFitsScreen(t *testing.T) {
	st := &detpb.State{GeneratedAt: tsAt(58)}
	rows := &detpb.QueryConnectionsResponse{Reports: []*detpb.ConnectionReportRow{{ObservedAt: tsAt(55), Node: "node-a"}}}
	chain := []string{"a", "b", "c", "d", "e"}
	for i := 0; i+1 < len(chain); i++ {
		rows.Connections = append(rows.Connections, crow(55, chain[i]+"-1", chain[i], "10.96.0.1:80", "shop/"+chain[i+1], 1, 0, 0, f64(1)))
	}
	p := buildTopology(topoInputOf(st, rows))
	if p.Width > 1380 {
		t.Errorf("5열 지도 폭 = %dpx, 1380px 이하여야 한다", p.Width)
	}
}
