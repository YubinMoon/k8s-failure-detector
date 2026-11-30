package sockdiag

import (
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

// readTimeout은 sock_diag 요청의 보내기·받기 제한 시간이다.
// NewHandleAt으로 만든 소켓에는 라이브러리가 제한 시간을 걸지 않아,
// 응답이 오지 않으면 수집 주기가 멈출 수 있어 직접 건다.
const readTimeout = time.Second

// Read는 hostProc 아래 pid 프로세스의 네트워크 namespace에서 TCP 소켓 목록(IPv4, IPv6)과 tcp_info를 읽는다.
// CAP_SYS_ADMIN(setns)과 CAP_SYS_PTRACE(다른 사용자로 실행되는 프로세스의 ns/net 열기)가 필요하다.
//
// 커널과 권한이 필요해 단위 테스트 대신 클러스터에서 확인한다.
// 하나라도 실패하면 받은 것까지 버리고 오류를 돌려준다(부분 결과를 쓰지 않는다).
func Read(hostProc string, pid int) ([]*netlink.InetDiagTCPInfoResp, error) {
	// 1. namespace 열기: Pod 프로세스의 /proc/<PID>/ns/net
	ns, err := netns.GetFromPath(filepath.Join(hostProc, strconv.Itoa(pid), "ns/net"))
	if err != nil {
		return nil, fmt.Errorf("open netns of pid %d: %w", pid, err)
	}
	defer ns.Close() // 주기마다 Pod마다 새로 열므로, 닫지 않으면 파일 디스크립터가 계속 늘어난다

	// 2. 소켓 만들기: family(NETLINK_INET_DIAG)를 꼭 넘긴다.
	// 넘기지 않으면 라이브러리는 기본 family(ROUTE, XFRM, NETFILTER) 소켓만 Pod namespace에 만들고,
	// sock_diag 요청 때 Agent 자신의 namespace에 새 소켓을 연다. 그러면 오류 없이 Agent의 소켓 목록이 돌아온다.
	// 소켓을 만드는 동안만 그 namespace에 들어갔다 나오며, 그동안 OS 스레드를 고정하는 처리는 라이브러리가 한다.
	h, err := netlink.NewHandleAt(ns, unix.NETLINK_INET_DIAG)
	if err != nil {
		return nil, fmt.Errorf("netlink socket in netns of pid %d: %w", pid, err)
	}
	defer h.Close()

	// 3. 제한 시간 걸기
	if err := h.SetSocketTimeout(readTimeout); err != nil {
		return nil, fmt.Errorf("netlink socket timeout: %w", err)
	}

	// 4. 읽기: IPv4, IPv6 한 번씩
	var all []*netlink.InetDiagTCPInfoResp
	for _, family := range []uint8{unix.AF_INET, unix.AF_INET6} {
		socks, err := h.SocketDiagTCPInfo(family)
		if err != nil {
			// 목록을 받는 도중 커널 쪽 목록이 바뀌면 결과와 함께 netlink.ErrDumpInterrupted가 온다.
			// 결과가 빠지거나 어긋났을 수 있으므로 쓰지 않고 읽기 실패로 다룬다.
			return nil, fmt.Errorf("sock_diag (family %d) of pid %d: %w", family, pid, err)
		}
		all = append(all, socks...)
	}
	return all, nil
}
