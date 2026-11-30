package sockdiag

import (
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/vishvananda/netlink"
)

// sock은 sock_diag 응답 한 줄을 만든다. info가 nil이면 tcp_info가 없는 응답이다.
func sock(state uint8, local, remote string, info *netlink.TCPInfo) *netlink.InetDiagTCPInfoResp {
	l, r := netip.MustParseAddrPort(local), netip.MustParseAddrPort(remote)
	return &netlink.InetDiagTCPInfoResp{
		InetDiagMsg: &netlink.Socket{State: state, ID: netlink.SocketID{
			Source: net.IP(l.Addr().AsSlice()), SourcePort: l.Port(),
			Destination: net.IP(r.Addr().AsSlice()), DestinationPort: r.Port(),
		}},
		TCPInfo: info,
	}
}

// info는 tcp_info다. rttUs는 tcpi_rtt(µs), retrans는 tcpi_retransmits.
func info(rttUs uint32, retrans uint8) *netlink.TCPInfo {
	return &netlink.TCPInfo{Rtt: rttUs, Retransmits: retrans}
}

func ms(v float64) *float64 { return &v }

const (
	est     = netlink.TCP_ESTABLISHED
	synSent = netlink.TCP_SYN_SENT
	listen  = netlink.TCP_LISTEN
)

func TestGroup(t *testing.T) {
	socks := []*netlink.InetDiagTCPInfoResp{
		// 받는 포트 7070(IPv4), 8080(IPv6 소켓)
		sock(listen, "0.0.0.0:7070", "0.0.0.0:0", nil),
		sock(listen, "[::]:8080", "[::]:0", nil),
		// 받는 포트로 들어온 연결은 상대 Pod의 Agent가 나가는 연결로 센다
		sock(est, "10.244.0.5:7070", "10.244.1.9:51000", info(900, 0)),
		sock(est, "[::ffff:10.244.0.5]:8080", "[::ffff:10.244.2.3]:41000", info(900, 0)),

		// 10.96.0.20:7070: IPv4 소켓과 IPv4-mapped IPv6 소켓을 같은 상대로 묶는다
		sock(est, "10.244.0.5:40001", "10.96.0.20:7070", info(1500, 0)),
		sock(est, "[::ffff:10.244.0.5]:40002", "[::ffff:10.96.0.20]:7070", info(4200, 0)),
		// SYN_SENT의 RTT는 최댓값에 넣지 않는다(재전송은 센다)
		sock(synSent, "10.244.0.5:40003", "10.96.0.20:7070", info(9_000_000, 2)),
		// tcp_info가 없는 소켓은 상태로만 센다
		sock(est, "10.244.0.5:40004", "10.96.0.20:7070", nil),

		// 재전송 중인 ESTABLISHED 소켓
		sock(est, "10.244.0.5:40005", "10.96.0.30:80", info(800, 1)),
		// 응답 없는 연결 시도만 있는 상대는 RTT가 없다
		sock(synSent, "10.244.0.5:40006", "10.96.0.40:5050", nil),
		// tcp_info가 있는 ESTABLISHED 소켓이 없으면 RTT가 없다
		sock(est, "10.244.0.5:40007", "10.96.0.50:3550", nil),
		// IPv6 상대는 그대로 둔다
		sock(est, "[fd00:10:244::5]:40012", "[fd00:10:96::a]:80", info(2000, 0)),

		// 닫히는 중인 소켓은 세지 않는다
		sock(netlink.TCP_TIME_WAIT, "10.244.0.5:40008", "10.96.0.60:9555", nil),
		sock(netlink.TCP_CLOSE_WAIT, "10.244.0.5:40013", "10.96.0.60:9555", info(100, 0)),
		// 루프백 상대는 세지 않는다(IPv4, IPv6, IPv4-mapped)
		sock(est, "127.0.0.1:40009", "127.0.0.1:15000", info(10, 0)),
		sock(est, "[::1]:40010", "[::1]:15000", info(10, 0)),
		sock(est, "[::ffff:127.0.0.1]:40011", "[::ffff:127.0.0.1]:15000", info(10, 0)),
	}

	want := []Conn{ // 상대 주소 순
		{Remote: netip.MustParseAddrPort("10.96.0.20:7070"), Established: 3, Connecting: 1, Retransmitting: 1, RTTms: ms(4.2)},
		{Remote: netip.MustParseAddrPort("10.96.0.30:80"), Established: 1, Retransmitting: 1, RTTms: ms(0.8)},
		{Remote: netip.MustParseAddrPort("10.96.0.40:5050"), Connecting: 1},
		{Remote: netip.MustParseAddrPort("10.96.0.50:3550"), Established: 1},
		{Remote: netip.MustParseAddrPort("[fd00:10:96::a]:80"), Established: 1, RTTms: ms(2)},
	}
	got := Group(socks)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Group()\n got %s\nwant %s", show(got), show(want))
	}
}

// 소켓이 없거나 세는 소켓이 없으면 빈 결과다(관측 실패가 아니라 연결 없음).
func TestGroupEmpty(t *testing.T) {
	for _, socks := range [][]*netlink.InetDiagTCPInfoResp{
		nil,
		{sock(listen, "0.0.0.0:7070", "0.0.0.0:0", nil)},
	} {
		if got := Group(socks); len(got) != 0 {
			t.Errorf("Group(%d개) = %s, want 없음", len(socks), show(got))
		}
	}
}

// show는 실패 메시지용으로 연결 목록을 한 줄씩 적는다(RTTms 포인터 대신 값을 보이게).
func show(conns []Conn) string {
	var b strings.Builder
	for _, c := range conns {
		rtt := "nil"
		if c.RTTms != nil {
			rtt = fmt.Sprint(*c.RTTms)
		}
		fmt.Fprintf(&b, "\n  %s est=%d conn=%d retrans=%d rtt=%s", c.Remote, c.Established, c.Connecting, c.Retransmitting, rtt)
	}
	return b.String()
}
