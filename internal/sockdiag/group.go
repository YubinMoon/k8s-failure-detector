// Package sockdiag는 Pod 네트워크 namespace의 TCP 소켓 목록을 sock_diag(netlink)로 읽고,
// Pod가 연 연결을 상대 주소마다 묶는다.
package sockdiag

import (
	"net/netip"
	"slices"

	"github.com/vishvananda/netlink"
)

// Conn은 Pod 하나가 상대 주소 하나로 연(나가는) TCP 연결을 묶은 값이다.
type Conn struct {
	Remote         netip.AddrPort // 상대 주소. IPv4-mapped IPv6 주소는 IPv4로 바꾼 값
	Established    uint32         // ESTABLISHED 소켓 수
	Connecting     uint32         // SYN_SENT 소켓 수 (응답 없는 연결 시도)
	Retransmitting uint32         // tcpi_retransmits가 1 이상인 소켓 수
	RTTms          *float64       // tcp_info가 있는 ESTABLISHED 소켓 RTT의 최댓값(ms). 그런 소켓이 없으면 nil
}

// Group은 Pod 하나의 소켓 목록에서 그 Pod가 연 연결만 골라 상대 주소마다 묶는다. 결과는 상대 주소 순이다.
//   - 나가는 연결만: LISTEN 소켓의 로컬 포트를 쓰는 소켓은 들어온 연결이라 뺀다. 들어온 연결은
//     상대 Pod의 Agent가 나가는 연결로 보고하므로, 받는 쪽에서도 세면 같은 연결을 두 번 센다.
//   - ESTABLISHED와 SYN_SENT만 센다. 닫히는 중인 소켓(TIME_WAIT 등)과 루프백 상대는 뺀다.
//   - tcp_info가 없는 소켓은 상태로만 세고, RTT 최댓값과 재전송 수에서는 뺀다.
func Group(socks []*netlink.InetDiagTCPInfoResp) []Conn {
	listening := map[uint16]bool{}
	for _, s := range socks {
		if s.InetDiagMsg.State == netlink.TCP_LISTEN {
			listening[s.InetDiagMsg.ID.SourcePort] = true
		}
	}

	byRemote := map[netip.AddrPort]*Conn{}
	for _, s := range socks {
		msg := s.InetDiagMsg
		if msg.State != netlink.TCP_ESTABLISHED && msg.State != netlink.TCP_SYN_SENT {
			continue
		}
		if listening[msg.ID.SourcePort] {
			continue
		}
		ip, ok := netip.AddrFromSlice(msg.ID.Destination)
		if !ok {
			continue
		}
		// Go 같은 런타임은 IPv6 소켓으로 IPv4 연결을 맺기도 해 ::ffff:10.0.0.1 같은 주소가 나온다.
		// IPv4로 바꿔 IPv4 소켓과 같은 상대로 묶는다. (netlink는 IPv4 소켓 주소도 16바이트로 준다)
		ip = ip.Unmap()
		if ip.IsLoopback() {
			continue
		}

		remote := netip.AddrPortFrom(ip, msg.ID.DestinationPort)
		c := byRemote[remote]
		if c == nil {
			c = &Conn{Remote: remote}
			byRemote[remote] = c
		}
		if msg.State == netlink.TCP_SYN_SENT {
			c.Connecting++
		} else {
			c.Established++
		}

		if s.TCPInfo == nil {
			continue
		}
		// tcpi_retransmits: 응답(ACK) 없이 재전송 타이머가 연달아 만료된 횟수. 응답을 받으면 0으로 돌아간다.
		if s.TCPInfo.Retransmits >= 1 {
			c.Retransmitting++
		}
		// RTT는 실제 트래픽으로 잰 ESTABLISHED 소켓만 본다(tcpi_rtt, µs → ms).
		// SYN_SENT 소켓의 값은 아직 응답을 받지 못한 초기값이다.
		if msg.State == netlink.TCP_ESTABLISHED {
			rtt := float64(s.TCPInfo.Rtt) / 1000
			if c.RTTms == nil || rtt > *c.RTTms {
				c.RTTms = &rtt
			}
		}
	}

	out := make([]Conn, 0, len(byRemote))
	for _, c := range byRemote {
		out = append(out, *c)
	}
	slices.SortFunc(out, func(a, b Conn) int { return a.Remote.Compare(b.Remote) })
	return out
}
