package procfs

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/YubinMoon/k8s-failure-detector/internal/rate"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

const (
	first   = pb.MissingReason_MISSING_REASON_FIRST_SAMPLE
	reset   = pb.MissingReason_MISSING_REASON_COUNTER_RESET
	readErr = pb.MissingReason_MISSING_REASON_READ_ERROR

	netHeader = "Inter-|   Receive                |  Transmit\n face |bytes    packets errs drop |bytes    packets errs drop\n"
)

func write(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadSamples(t *testing.T) {
	// 기대값은 testdata 파일을 눈으로 읽어 적은 상수다.
	st, err := ReadStat("testdata/stat")
	if want := (CPUStat{Total: 560042458, Idle: 539910731, Cores: 8}); err != nil || st != want {
		t.Errorf("ReadStat = %+v, %v; want %+v", st, err, want)
	}
	mem, err := ReadMeminfo("testdata/meminfo")
	if want := (Meminfo{TotalBytes: 32791072768, AvailableBytes: 23204139008}); err != nil || mem != want {
		t.Errorf("ReadMeminfo = %+v, %v; want %+v", mem, err, want)
	}
	devs, err := ReadNetDev("testdata/netdev")
	if err != nil || len(devs) != 32 {
		t.Fatalf("ReadNetDev = %d개, %v; want 32개", len(devs), err)
	}
	if want := (NetDev{Iface: "enp2s0", RxBytes: 41835425765, RxDrops: 126379, TxBytes: 20652391040}); devs[1] != want {
		t.Errorf("devs[1] = %+v; want %+v", devs[1], want)
	}
	if want := (NetDev{Iface: "docker0", RxBytes: 21605507, TxBytes: 6189547109, TxDrops: 567}); devs[6] != want {
		t.Errorf("devs[6] = %+v; want %+v", devs[6], want)
	}
}

func TestReadErrors(t *testing.T) {
	stat := func(p string) error { _, err := ReadStat(p); return err }
	mem := func(p string) error { _, err := ReadMeminfo(p); return err }
	net := func(p string) error { _, err := ReadNetDev(p); return err }
	tests := []struct {
		name    string
		read    func(string) error
		content string
	}{
		{"stat 빈 파일", stat, ""},
		{"stat cpu 줄 값 부족", stat, "cpu  1 2 3 4 5 6 7\ncpu0 1 2 3 4 5 6 7 8\n"},
		{"stat cpu 줄 숫자 아님", stat, "cpu  1 2 x 4 5 6 7 8\ncpu0 1 2 3 4 5 6 7 8\n"},
		{"stat 합계 줄 없음", stat, "cpu0 1 2 3 4 5 6 7 8\n"},
		{"stat cpuN 줄 없음", stat, "cpu  1 2 3 4 5 6 7 8\nintr 5\n"},
		{"meminfo 빈 파일", mem, ""},
		{"meminfo MemAvailable 없음", mem, "MemTotal: 1000 kB\nMemFree: 10 kB\n"},
		{"meminfo MemTotal 없음", mem, "MemAvailable: 1000 kB\n"},
		{"meminfo 숫자 아님", mem, "MemTotal: x kB\nMemAvailable: 1 kB\n"},
		{"meminfo Available이 Total보다 큼", mem, "MemTotal: 1 kB\nMemAvailable: 2 kB\n"},
		{"netdev 값 부족", net, netHeader + "eth0: 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15\n"},
		{"netdev 숫자 아님", net, netHeader + "eth0: 1 2 3 4 5 6 7 8 x 10 11 12 13 14 15 16\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.read(write(t, filepath.Join(t.TempDir(), "f"), tt.content)); err == nil {
				t.Error("오류가 나야 한다")
			}
		})
	}
	if err := stat(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("없는 파일은 오류가 나야 한다")
	}
}

func TestReadNetDevNames(t *testing.T) {
	path := write(t, filepath.Join(t.TempDir(), "dev"), netHeader+
		"eth0:1: 10 0 1 2 0 0 0 0 20 0 3 4 0 0 0 0\n"+ // 이름에 ':' 포함
		"  eth1:123 0 0 0 0 0 0 0 456 0 0 0 0 0 0 0\n") // 이름과 값이 붙음
	devs, err := ReadNetDev(path)
	want := []NetDev{
		{Iface: "eth0:1", RxBytes: 10, RxErrors: 1, RxDrops: 2, TxBytes: 20, TxErrors: 3, TxDrops: 4},
		{Iface: "eth1", RxBytes: 123, TxBytes: 456},
	}
	if err != nil || len(devs) != 2 || devs[0] != want[0] || devs[1] != want[1] {
		t.Errorf("ReadNetDev = %+v, %v; want %+v", devs, err, want)
	}
	// 머리말뿐이면 빈 목록과 nil
	if devs, err := ReadNetDev(write(t, path, netHeader)); err != nil || len(devs) != 0 {
		t.Errorf("머리말만: %+v, %v", devs, err)
	}
}

// fakeProc은 가짜 /proc을 만든다. stat이 ""이면 stat 파일을 지운다.
func fakeProc(t *testing.T, dir, stat string, ethRx, ethTx uint64) {
	t.Helper()
	if stat == "" {
		_ = os.Remove(filepath.Join(dir, "stat"))
	} else {
		write(t, filepath.Join(dir, "stat"), stat+"cpu0 1 1 1 1 1 1 1 1\ncpu1 1 1 1 1 1 1 1 1\nintr 5\n")
	}
	write(t, filepath.Join(dir, "meminfo"), "MemTotal:  1000 kB\nMemFree: 1 kB\nMemAvailable:   250 kB\n")
	dev := func(name string, rx, tx uint64) string {
		return fmt.Sprintf("%s: %d 0 5 6 0 0 0 0 %d 0 7 8 0 0 0 0\n", name, rx, tx)
	}
	write(t, filepath.Join(dir, "1/net/dev"), netHeader+dev("lo", 9, 9)+dev("eth0", ethRx, ethTx)+dev("veth12ab", 9, 9))
}

func has(missing []*pb.Missing, target, field string, reason pb.MissingReason) bool {
	for _, m := range missing {
		if m.Source == pb.MissingSource_MISSING_SOURCE_PROCFS && m.Target == target && m.Field == field && m.Reason == reason {
			return true
		}
	}
	return false
}

func near(got *float64, want float64) bool { return got != nil && math.Abs(*got-want) < 1e-9 }

const (
	stat1 = "cpu  100 0 100 700 100 0 0 0 0 0\n"  // total 1000, idle 800
	stat2 = "cpu  250 0 150 1200 200 0 0 0 0 0\n" // total 1800, idle 1400
)

func TestNode(t *testing.T) {
	dir := t.TempDir()
	tr := rate.NewTracker()
	exclude := []string{"lo", "veth"}
	t0 := time.Now()

	// (1) 첫 호출: 비율만 비고 나머지는 채워진다.
	fakeProc(t, dir, stat1, 1000, 2000)
	m, missing, err := Node(dir, "n1", exclude, tr, t0)
	if err != nil {
		t.Fatal(err)
	}
	if m.CpuPercent != nil || m.GetCpuCores() != 2 || m.CpuCores == nil {
		t.Errorf("cpu: %v", m)
	}
	if m.GetMemoryBytes() != 768000 || m.GetMemoryTotalBytes() != 1024000 || !near(m.MemoryPercent, 75) {
		t.Errorf("memory: %v", m)
	}
	// (5) lo, veth 제외
	if len(m.Network) != 1 || m.Network[0].Iface != "eth0" {
		t.Fatalf("network: %v", m.Network)
	}
	n := m.Network[0]
	if n.RxBps != nil || n.TxBps != nil || n.GetRxBytes() != 1000 || n.GetTxBytes() != 2000 ||
		n.GetRxErrors() != 5 || n.GetRxDrops() != 6 || n.GetTxErrors() != 7 || n.GetTxDrops() != 8 {
		t.Errorf("eth0: %v", n)
	}
	if len(missing) != 3 || !has(missing, "n1", "cpu_percent", first) || !has(missing, "eth0", "rx_bps", first) || !has(missing, "eth0", "tx_bps", first) {
		t.Errorf("missing: %v", missing)
	}

	// (2)(6) 10초 뒤: Δtotal 800, Δidle 600 → 25%. rx +5000 → 500 B/s, tx 그대로 → 0으로 채움.
	fakeProc(t, dir, stat2, 6000, 2000)
	m, missing, err = Node(dir, "n1", exclude, tr, t0.Add(10*time.Second))
	n = m.Network[0]
	if err != nil || len(missing) != 0 || !near(m.CpuPercent, 25) || !near(n.RxBps, 500) || !near(n.TxBps, 0) {
		t.Errorf("두 번째: %v, missing %v, err %v", m, missing, err)
	}

	// (3) 카운터 감소
	fakeProc(t, dir, stat1, 10, 2000)
	m, missing, _ = Node(dir, "n1", exclude, tr, t0.Add(20*time.Second))
	n = m.Network[0]
	if m.CpuPercent != nil || n.RxBps != nil || !near(n.TxBps, 0) || n.GetRxBytes() != 10 ||
		len(missing) != 2 || !has(missing, "n1", "cpu_percent", reset) || !has(missing, "eth0", "rx_bps", reset) {
		t.Errorf("감소: %v, missing %v", m, missing)
	}

	// jiffies가 늘지 않으면 비율을 0으로 채우지 않고 비운다.
	m, missing, _ = Node(dir, "n1", exclude, tr, t0.Add(30*time.Second))
	if m.CpuPercent != nil || len(missing) != 1 || !has(missing, "n1", "cpu_percent", first) {
		t.Errorf("total 변화 없음: %v, missing %v", m, missing)
	}

	// (4) stat만 없음
	fakeProc(t, dir, "", 20, 2000)
	m, missing, err = Node(dir, "n1", exclude, tr, t0.Add(40*time.Second))
	if err == nil || m.CpuPercent != nil || m.CpuCores != nil || m.MemoryBytes == nil || !near(m.Network[0].RxBps, 1) ||
		len(missing) != 2 || !has(missing, "n1", "cpu_percent", readErr) || !has(missing, "n1", "cpu_cores", readErr) {
		t.Errorf("stat 없음: %v, missing %v, err %v", m, missing, err)
	}
}

func TestNodeNoExcludeAndAllMissing(t *testing.T) {
	dir := t.TempDir()
	fakeProc(t, dir, stat1, 1, 1)
	m, _, err := Node(dir, "n1", nil, rate.NewTracker(), time.Now())
	if err != nil || len(m.Network) != 3 {
		t.Errorf("제외 목록 없음: %v, %v", m.Network, err)
	}

	m, missing, err := Node(t.TempDir(), "n1", nil, rate.NewTracker(), time.Now())
	if err == nil || len(missing) != 6 || !has(missing, "n1", "network", readErr) || !has(missing, "n1", "memory_percent", readErr) ||
		m.CpuCores != nil || m.MemoryBytes != nil || m.MemoryTotalBytes != nil || m.MemoryPercent != nil || m.Network != nil {
		t.Errorf("모두 없음: %v, missing %v, err %v", m, missing, err)
	}
}

func TestNodeHostSmoke(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux 전용")
	}
	tr := rate.NewTracker()
	_, _, _ = Node("/proc", "host", []string{"lo", "veth"}, tr, time.Now())
	time.Sleep(200 * time.Millisecond) // 실제 jiffies가 늘어야 cpu_percent가 나온다
	m, missing, err := Node("/proc", "host", []string{"lo", "veth"}, tr, time.Now())
	t.Logf("cpu_cores=%d cpu_percent=%.2f memory_bytes=%d memory_total_bytes=%d memory_percent=%.2f ifaces=%d missing=%d err=%v",
		m.GetCpuCores(), m.GetCpuPercent(), m.GetMemoryBytes(), m.GetMemoryTotalBytes(), m.GetMemoryPercent(), len(m.Network), len(missing), err)
	if m.GetCpuCores() < 1 || m.GetMemoryTotalBytes() == 0 || m.MemoryBytes == nil || m.GetMemoryBytes() > m.GetMemoryTotalBytes() {
		t.Errorf("호스트 값이 이상하다: %v", m)
	}
	if m.CpuPercent != nil && (*m.CpuPercent < 0 || *m.CpuPercent > 100) {
		t.Errorf("cpu_percent 범위 밖: %v", *m.CpuPercent)
	}
}
