// Package procfs는 /proc 파일을 읽어 노드 메트릭을 만든다.
package procfs

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/YubinMoon/k8s-failure-detector/internal/rate"
	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

// CPUStat은 /proc/stat의 누적 jiffies다. Idle = idle + iowait.
type CPUStat struct {
	Total, Idle uint64
	Cores       uint32
}

type Meminfo struct{ TotalBytes, AvailableBytes uint64 }

// NetDev는 인터페이스 하나의 누적 카운터다.
type NetDev struct {
	Iface                      string
	RxBytes, RxErrors, RxDrops uint64
	TxBytes, TxErrors, TxDrops uint64
}

// numbers는 공백으로 나뉜 앞쪽 n개 값을 숫자로 바꾼다.
func numbers(s string, n int) ([]uint64, error) {
	fields := strings.Fields(s)
	if len(fields) < n {
		return nil, fmt.Errorf("값이 %d개 미만: %q", n, s)
	}
	out := make([]uint64, n)
	for i := range out {
		v, err := strconv.ParseUint(fields[i], 10, 64)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func ReadStat(path string) (CPUStat, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return CPUStat{}, err
	}
	var st CPUStat
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		rest, ok := strings.CutPrefix(line, "cpu")
		switch {
		case !ok || rest == "":
		case rest[0] == ' ':
			v, err := numbers(rest, 8)
			if err != nil {
				return CPUStat{}, fmt.Errorf("%s: %w", path, err)
			}
			for _, n := range v {
				st.Total += n
			}
			st.Idle = v[3] + v[4]
			found = true
		case rest[0] >= '0' && rest[0] <= '9':
			st.Cores++
		}
	}
	if !found || st.Cores == 0 {
		return CPUStat{}, fmt.Errorf("%s: cpu 합계 줄 또는 cpuN 줄이 없다", path)
	}
	return st, nil
}

func ReadMeminfo(path string) (Meminfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Meminfo{}, err
	}
	var m Meminfo
	found := 0
	for _, line := range strings.Split(string(data), "\n") {
		name, rest, _ := strings.Cut(line, ":")
		var dst *uint64
		switch name {
		case "MemTotal":
			dst = &m.TotalBytes
		case "MemAvailable":
			dst = &m.AvailableBytes
		default:
			continue
		}
		v, err := numbers(rest, 1)
		if err != nil {
			return Meminfo{}, fmt.Errorf("%s: %w", path, err)
		}
		*dst = v[0] * 1024 // kB
		found++
	}
	// 사용량(Total − Available)과 사용률을 계산할 수 없는 값도 오류로 본다.
	if found != 2 || m.TotalBytes == 0 || m.AvailableBytes > m.TotalBytes {
		return Meminfo{}, fmt.Errorf("%s: MemTotal·MemAvailable이 없거나 맞지 않는다", path)
	}
	return m, nil
}

func ReadNetDev(path string) ([]NetDev, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var devs []NetDev
	for _, line := range strings.Split(string(data), "\n") {
		// 이름에 ':'가 들어갈 수 있어(eth0:1) 마지막 ':'에서 나눈다. 머리말 줄에는 ':'가 없다.
		i := strings.LastIndex(line, ":")
		if i < 0 {
			continue
		}
		v, err := numbers(line[i+1:], 16)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		devs = append(devs, NetDev{
			Iface:   strings.TrimSpace(line[:i]),
			RxBytes: v[0], RxErrors: v[2], RxDrops: v[3],
			TxBytes: v[8], TxErrors: v[10], TxDrops: v[11],
		})
	}
	return devs, nil
}

// Node는 hostProc 아래 stat, meminfo, 1/net/dev를 읽어 NodeMetrics를 만든다.
// 읽지 못했거나 아직 계산할 수 없는 값은 비우고 missing에 담는다.
// err는 읽기 실패를 묶은 진단용이며, err가 있어도 m과 missing은 유효하다.
func Node(hostProc, node string, excludePrefixes []string, tr *rate.Tracker, now time.Time) (m *pb.NodeMetrics, missing []*pb.Missing, err error) {
	const readError = pb.MissingReason_MISSING_REASON_READ_ERROR
	m = &pb.NodeMetrics{}
	var errs []error
	miss := func(target string, reason pb.MissingReason, fields ...string) {
		for _, f := range fields {
			missing = append(missing, &pb.Missing{Source: pb.MissingSource_MISSING_SOURCE_PROCFS, Target: target, Field: f, Reason: reason})
		}
	}

	if st, err := ReadStat(filepath.Join(hostProc, "stat")); err != nil {
		errs = append(errs, err)
		miss(node, readError, "cpu_percent", "cpu_cores")
	} else {
		m.CpuCores = &st.Cores
		total, r1 := tr.Rate("node/cpu/total", st.Total, now)
		idle, r2 := tr.Rate("node/cpu/idle", st.Idle, now)
		reason := cmp.Or(r1, r2)
		if reason == 0 && total <= 0 {
			// jiffies가 늘지 않은 구간은 비율을 만들 수 없다.
			reason = pb.MissingReason_MISSING_REASON_FIRST_SAMPLE
		}
		if reason != 0 {
			miss(node, reason, "cpu_percent")
		} else {
			pct := (1 - idle/total) * 100
			if pct < 0 {
				pct = 0
			} else if pct > 100 {
				pct = 100
			}
			m.CpuPercent = &pct
		}
	}

	if mem, err := ReadMeminfo(filepath.Join(hostProc, "meminfo")); err != nil {
		errs = append(errs, err)
		miss(node, readError, "memory_bytes", "memory_total_bytes", "memory_percent")
	} else {
		used := mem.TotalBytes - mem.AvailableBytes
		pct := float64(used) / float64(mem.TotalBytes) * 100
		m.MemoryBytes = &used
		m.MemoryTotalBytes = &mem.TotalBytes
		m.MemoryPercent = &pct
	}

	devs, err := ReadNetDev(filepath.Join(hostProc, "1/net/dev"))
	if err != nil {
		errs = append(errs, err)
		miss(node, readError, "network")
	}
	bps := func(iface, dir string, value uint64) *float64 {
		v, reason := tr.Rate("node/net/"+iface+"/"+dir, value, now)
		if reason != 0 {
			miss(iface, reason, dir+"_bps")
			return nil
		}
		return &v
	}
	for _, d := range devs {
		if hasAnyPrefix(d.Iface, excludePrefixes) {
			continue
		}
		m.Network = append(m.Network, &pb.InterfaceMetrics{
			Iface:    d.Iface,
			RxBytes:  &d.RxBytes,
			TxBytes:  &d.TxBytes,
			RxBps:    bps(d.Iface, "rx", d.RxBytes),
			TxBps:    bps(d.Iface, "tx", d.TxBytes),
			RxErrors: &d.RxErrors,
			TxErrors: &d.TxErrors,
			RxDrops:  &d.RxDrops,
			TxDrops:  &d.TxDrops,
		})
	}
	return m, missing, errors.Join(errs...)
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
