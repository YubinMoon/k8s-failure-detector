package collector

import (
	"errors"
	"fmt"
	"math"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

const (
	// SQLite에 시각을 int64 나노초로 저장할 때 오버플로 없이 표현할 수 있는 범위(약 1677년 ~ 2262년)다.
	// 이 범위를 벗어나면 time.Time.UnixNano() 결과가 int64를 넘쳐 잘못된 시각으로 바뀐다.
	minUnixNanoSec int64 = -9223372037
	minUnixNanoNs  int32 = 145224192
	maxUnixNanoSec int64 = 9223372036
	maxUnixNanoNs  int32 = 854775807
)

// validateReport는 Report 1건의 필수 식별자, 시각, 하위 메트릭·프로브·누락 기록을 모두 검사한다.
func validateReport(r *pb.Report) error {
	if r == nil {
		return errors.New("report is nil")
	}
	if r.AgentId == "" {
		return errors.New("agent_id is required")
	}
	if r.Node == "" {
		return errors.New("node is required")
	}
	if err := validateUint64("seq", r.Seq); err != nil {
		return err
	}
	if err := validateTimestamp("observed_at", r.ObservedAt); err != nil {
		return err
	}
	if err := validateNodeMetrics(r.NodeMetrics); err != nil {
		return err
	}
	if err := validatePods(r.Pods); err != nil {
		return err
	}
	if err := validateProbes(r.Probes); err != nil {
		return err
	}
	if err := validateNodeProbes(r.NodeProbes); err != nil {
		return err
	}
	return validateMissing(r.Missing)
}

// validateNodeMetrics는 노드 CPU/메모리 수치와 인터페이스별 네트워크 지표를 검사한다.
func validateNodeMetrics(nm *pb.NodeMetrics) error {
	if nm == nil {
		return nil
	}
	if err := validateOptFloat("node_metrics.cpu_percent", nm.CpuPercent); err != nil {
		return err
	}
	if err := validateOptUint64("node_metrics.memory_bytes", nm.MemoryBytes); err != nil {
		return err
	}
	if err := validateOptUint64("node_metrics.memory_total_bytes", nm.MemoryTotalBytes); err != nil {
		return err
	}
	if err := validateOptFloat("node_metrics.memory_percent", nm.MemoryPercent); err != nil {
		return err
	}
	for i, iface := range nm.Network {
		if iface == nil {
			return fmt.Errorf("interfaces[%d] is nil", i)
		}
		if iface.Iface == "" {
			return fmt.Errorf("interfaces[%d].iface is required", i)
		}
		prefix := fmt.Sprintf("interfaces[%d]", i)
		if err := validateOptUint64(prefix+".rx_bytes", iface.RxBytes); err != nil {
			return err
		}
		if err := validateOptUint64(prefix+".tx_bytes", iface.TxBytes); err != nil {
			return err
		}
		if err := validateOptFloat(prefix+".rx_bps", iface.RxBps); err != nil {
			return err
		}
		if err := validateOptFloat(prefix+".tx_bps", iface.TxBps); err != nil {
			return err
		}
		if err := validateOptUint64(prefix+".rx_errors", iface.RxErrors); err != nil {
			return err
		}
		if err := validateOptUint64(prefix+".tx_errors", iface.TxErrors); err != nil {
			return err
		}
		if err := validateOptUint64(prefix+".rx_drops", iface.RxDrops); err != nil {
			return err
		}
		if err := validateOptUint64(prefix+".tx_drops", iface.TxDrops); err != nil {
			return err
		}
	}
	return nil
}

// validatePods는 각 파드의 필수 이름(namespace, pod), 네트워크, 컨테이너 지표를 검사한다.
func validatePods(pods []*pb.PodMetrics) error {
	for i, p := range pods {
		if p == nil {
			return fmt.Errorf("pods[%d] is nil", i)
		}
		if p.Namespace == "" {
			return fmt.Errorf("pods[%d].namespace is required", i)
		}
		if p.Pod == "" {
			return fmt.Errorf("pods[%d].pod is required", i)
		}
		if p.Network != nil {
			prefix := fmt.Sprintf("pods[%d].network", i)
			if err := validateOptUint64(prefix+".rx_bytes", p.Network.RxBytes); err != nil {
				return err
			}
			if err := validateOptUint64(prefix+".tx_bytes", p.Network.TxBytes); err != nil {
				return err
			}
			if err := validateOptFloat(prefix+".rx_bps", p.Network.RxBps); err != nil {
				return err
			}
			if err := validateOptFloat(prefix+".tx_bps", p.Network.TxBps); err != nil {
				return err
			}
		}
		for j, c := range p.Containers {
			if c == nil {
				return fmt.Errorf("pods[%d].containers[%d] is nil", i, j)
			}
			if c.Name == "" {
				return fmt.Errorf("pods[%d].containers[%d].name is required", i, j)
			}
			prefix := fmt.Sprintf("pods[%d].containers[%d]", i, j)
			if err := validateOptFloat(prefix+".cpu_millicores", c.CpuMillicores); err != nil {
				return err
			}
			if err := validateOptUint64(prefix+".memory_bytes", c.MemoryBytes); err != nil {
				return err
			}
			if err := validateOptFloat(prefix+".cpu_limit_millicores", c.CpuLimitMillicores); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateProbes는 파드 대상 프로브의 대상명, 프로토콜·결과 열거형, 지연 시간을 검사한다.
func validateProbes(probes []*pb.Probe) error {
	for i, pr := range probes {
		if pr == nil {
			return fmt.Errorf("probes[%d] is nil", i)
		}
		if pr.TargetPod == "" {
			return fmt.Errorf("probes[%d].target_pod is required", i)
		}
		prefix := fmt.Sprintf("probes[%d]", i)
		if pr.Protocol != nil {
			if err := validateEnum(prefix+".protocol", int32(*pr.Protocol), pb.ProbeProtocol_name); err != nil {
				return err
			}
		}
		if err := validateEnum(prefix+".result", int32(pr.Result), pb.ProbeResult_name); err != nil {
			return err
		}
		if err := validateOptFloat(prefix+".latency_ms", pr.LatencyMs); err != nil {
			return err
		}
	}
	return nil
}

// validateNodeProbes는 노드 간 프로브의 대상 노드, 필수 TCP 결과, 선택적 gRPC 결과를 검사한다.
func validateNodeProbes(nodeProbes []*pb.NodeProbe) error {
	for i, np := range nodeProbes {
		if np == nil {
			return fmt.Errorf("node_probes[%d] is nil", i)
		}
		if np.TargetNode == "" {
			return fmt.Errorf("node_probes[%d].target_node is required", i)
		}
		prefix := fmt.Sprintf("node_probes[%d]", i)
		if np.Tcp == nil {
			return fmt.Errorf("%s.tcp is required", prefix)
		}
		if err := validateProbeOutcome(prefix+".tcp", np.Tcp); err != nil {
			return err
		}
		if np.Grpc != nil {
			if err := validateProbeOutcome(prefix+".grpc", np.Grpc); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateProbeOutcome은 프로브 결과 열거형과 지연 시간(latency_ms)을 검사한다.
func validateProbeOutcome(field string, o *pb.ProbeOutcome) error {
	if err := validateEnum(field+".result", int32(o.Result), pb.ProbeResult_name); err != nil {
		return err
	}
	return validateOptFloat(field+".latency_ms", o.LatencyMs)
}

// validateMissing은 메트릭 누락 기록의 출처, 대상, 필드명, 누락 사유를 검사한다.
func validateMissing(missing []*pb.Missing) error {
	for i, m := range missing {
		if m == nil {
			return fmt.Errorf("missing[%d] is nil", i)
		}
		prefix := fmt.Sprintf("missing[%d]", i)
		if err := validateEnum(prefix+".source", int32(m.Source), pb.MissingSource_name); err != nil {
			return err
		}
		if m.Target == "" {
			return fmt.Errorf("%s.target is required", prefix)
		}
		if m.Field == "" {
			return fmt.Errorf("%s.field is required", prefix)
		}
		if err := validateEnum(prefix+".reason", int32(m.Reason), pb.MissingReason_name); err != nil {
			return err
		}
	}
	return nil
}

// validateConnectionReport는 연결 보고의 필수 식별자, 시각, 연결 행, 누락 기록을 검사한다.
func validateConnectionReport(r *pb.ConnectionReport) error {
	if r == nil {
		return errors.New("connection report is nil")
	}
	if r.AgentId == "" {
		return errors.New("agent_id is required")
	}
	if r.Node == "" {
		return errors.New("node is required")
	}
	if err := validateTimestamp("observed_at", r.ObservedAt); err != nil {
		return err
	}
	if err := validateConnections(r.Connections); err != nil {
		return err
	}
	return validateMissing(r.Missing)
}

// validateConnections는 각 연결 행의 필수 이름(namespace, pod, remote)과 RTT를 검사한다.
// remote_namespace와 remote_service는 상대 이름을 붙이지 못하면 비어 있으므로 검사하지 않는다.
func validateConnections(conns []*pb.Connection) error {
	for i, c := range conns {
		if c == nil {
			return fmt.Errorf("connections[%d] is nil", i)
		}
		if c.Namespace == "" {
			return fmt.Errorf("connections[%d].namespace is required", i)
		}
		if c.Pod == "" {
			return fmt.Errorf("connections[%d].pod is required", i)
		}
		if c.Remote == "" {
			return fmt.Errorf("connections[%d].remote is required", i)
		}
		if err := validateOptFloat(fmt.Sprintf("connections[%d].rtt_ms", i), c.RttMs); err != nil {
			return err
		}
		// RTT는 음수일 수 없다. 다른 실수 지표와 달리 연결 행의 rtt_ms에만 적용하는 검사다.
		if c.RttMs != nil && *c.RttMs < 0 {
			return fmt.Errorf("connections[%d].rtt_ms must not be negative", i)
		}
	}
	return nil
}

// validateHeartbeat는 하트비트의 필수 식별자, 시각(started_at, sent_at), 카운터 범위를 검사한다.
func validateHeartbeat(hb *pb.Heartbeat) error {
	if hb == nil {
		return errors.New("heartbeat is nil")
	}
	if hb.AgentId == "" {
		return errors.New("agent_id is required")
	}
	if hb.Node == "" {
		return errors.New("node is required")
	}
	if err := validateUint64("seq", hb.Seq); err != nil {
		return err
	}
	if err := validateTimestamp("started_at", hb.StartedAt); err != nil {
		return err
	}
	if err := validateTimestamp("sent_at", hb.SentAt); err != nil {
		return err
	}
	if err := validateUint64("send_failures", hb.SendFailures); err != nil {
		return err
	}
	return validateUint64("dropped_reports", hb.DroppedReports)
}

// parseQueryRange는 조회 요청의 기간을 검사해 UTC 시각으로 바꾼다. to가 없으면 nil을 돌려준다.
func parseQueryRange(req *detpb.QueryRequest) (time.Time, *time.Time, error) {
	if req == nil {
		return time.Time{}, nil, errors.New("request is required")
	}
	if err := validateTimestamp("from", req.From); err != nil {
		return time.Time{}, nil, err
	}
	from := req.From.AsTime().UTC()

	if req.To == nil {
		return from, nil, nil
	}
	if err := validateTimestamp("to", req.To); err != nil {
		return time.Time{}, nil, err
	}
	to := req.To.AsTime().UTC()
	if !from.Before(to) {
		return time.Time{}, nil, errors.New("from must be before to")
	}
	return from, &to, nil
}

// validateTimestamp는 필수 시각 필드가 존재하고, Protobuf 형식이 유효하며,
// int64 나노초(1677년~2262년) 범위 안에 있는지 검사한다.
func validateTimestamp(field string, ts *timestamppb.Timestamp) error {
	if ts == nil {
		return fmt.Errorf("%s is required", field)
	}
	if !ts.IsValid() {
		return fmt.Errorf("%s is invalid", field)
	}
	sec, ns := ts.GetSeconds(), ts.GetNanos()
	if sec < minUnixNanoSec || (sec == minUnixNanoSec && ns < minUnixNanoNs) {
		return fmt.Errorf("%s out of int64 nanosecond range", field)
	}
	if sec > maxUnixNanoSec || (sec == maxUnixNanoSec && ns > maxUnixNanoNs) {
		return fmt.Errorf("%s out of int64 nanosecond range", field)
	}
	return nil
}

// validateOptFloat는 선택적 실수(*float64)가 nil이면 허용하고, 값이 있으면 NaN과 Inf를 거부한다.
// SQLite는 NaN을 NULL로 저장하기 때문에, 실제 누락(NULL)과 비정상 계산값이 섞이지 않게 미리 차단한다.
func validateOptFloat(field string, v *float64) error {
	if v == nil {
		return nil
	}
	if math.IsNaN(*v) || math.IsInf(*v, 0) {
		return fmt.Errorf("%s must be a finite number", field)
	}
	return nil
}

// validateUint64는 uint64 값이 int64 최댓값(2^63-1) 이하인지 검사한다.
// SQLite 정수는 부호 있는 64비트(int64)만 지원하므로, 2^63 이상은 손실 없이 저장할 수 없다.
func validateUint64(field string, v uint64) error {
	if v > math.MaxInt64 {
		return fmt.Errorf("%s exceeds int64 max", field)
	}
	return nil
}

// validateOptUint64는 선택적 uint64 포인터가 nil이면 허용하고, 값이 있으면 validateUint64로 검사한다.
func validateOptUint64(field string, v *uint64) error {
	if v == nil {
		return nil
	}
	return validateUint64(field, *v)
}

// validateEnum은 protobuf 열거형 값이 미지정(0)이거나 정의되지 않은 숫자일 때 오류를 반환한다.
func validateEnum(field string, val int32, names map[int32]string) error {
	if val == 0 {
		return fmt.Errorf("%s is unspecified", field)
	}
	if _, ok := names[val]; !ok {
		return fmt.Errorf("%s has unknown value %d", field, val)
	}
	return nil
}
