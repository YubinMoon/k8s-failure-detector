package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// Query는 단일 읽기 트랜잭션으로 8개 테이블을 조회해 같은 시점의 스냅샷을 반환한다.
// 조회 구간은 [from, to)이며, to가 nil이면 from 이상 전체를 읽는다.
func (s *Store) Query(ctx context.Context, from time.Time, to *time.Time) (*detpb.QueryResponse, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin read tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	obsCond, obsArgs := queryCondition("observed_at", from, to)
	hbCond, hbArgs := queryCondition("received_at", from, to)

	reports, err := queryReports(ctx, tx, obsCond, obsArgs)
	if err != nil {
		return nil, err
	}
	interfaces, err := queryInterfaces(ctx, tx, obsCond, obsArgs)
	if err != nil {
		return nil, err
	}
	pods, err := queryPods(ctx, tx, obsCond, obsArgs)
	if err != nil {
		return nil, err
	}
	containers, err := queryContainers(ctx, tx, obsCond, obsArgs)
	if err != nil {
		return nil, err
	}
	probes, err := queryProbes(ctx, tx, obsCond, obsArgs)
	if err != nil {
		return nil, err
	}
	nodeProbes, err := queryNodeProbes(ctx, tx, obsCond, obsArgs)
	if err != nil {
		return nil, err
	}
	missing, err := queryMissing(ctx, tx, obsCond, obsArgs)
	if err != nil {
		return nil, err
	}
	heartbeats, err := queryHeartbeats(ctx, tx, hbCond, hbArgs)
	if err != nil {
		return nil, err
	}

	return &detpb.QueryResponse{
		Reports:    reports,
		Interfaces: interfaces,
		Pods:       pods,
		Containers: containers,
		Probes:     probes,
		NodeProbes: nodeProbes,
		Missing:    missing,
		Heartbeats: heartbeats,
	}, nil
}

// queryCondition은 from 이상, to 미만 조건절을 만든다. 같은 시각의 행은 삽입 순서(rowid)로 정렬한다.
func queryCondition(tsCol string, from time.Time, to *time.Time) (string, []any) {
	fromNS := from.UTC().UnixNano()
	if to != nil {
		clause := "WHERE " + tsCol + " >= ? AND " + tsCol + " < ? ORDER BY " + tsCol + ", rowid"
		return clause, []any{fromNS, to.UTC().UnixNano()}
	}
	clause := "WHERE " + tsCol + " >= ? ORDER BY " + tsCol + ", rowid"
	return clause, []any{fromNS}
}

func queryReports(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.ReportRow, error) {
	query := `SELECT agent_id, node, seq, observed_at, received_at,
		cpu_percent, cpu_cores, memory_bytes, memory_total_bytes, memory_percent
		FROM reports ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query reports: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.ReportRow
	for rows.Next() {
		var (
			agentID, node string
			seq           int64
			obsNS, recNS  int64
			cpuPct        sql.NullFloat64
			cpuCores      sql.NullInt64
			memBytes      sql.NullInt64
			memTotal      sql.NullInt64
			memPct        sql.NullFloat64
		)
		if err := rows.Scan(
			&agentID, &node, &seq, &obsNS, &recNS,
			&cpuPct, &cpuCores, &memBytes, &memTotal, &memPct,
		); err != nil {
			return nil, fmt.Errorf("query reports: %w", err)
		}
		out = append(out, &detpb.ReportRow{
			AgentId:          agentID,
			Node:             node,
			Seq:              uint64(seq),
			ObservedAt:       nsToTimestamp(obsNS),
			ReceivedAt:       nsToTimestamp(recNS),
			CpuPercent:       nullFloat64(cpuPct),
			CpuCores:         nullUint32(cpuCores),
			MemoryBytes:      nullUint64(memBytes),
			MemoryTotalBytes: nullUint64(memTotal),
			MemoryPercent:    nullFloat64(memPct),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query reports: %w", err)
	}
	// 연결을 1개만 쓰므로 다음 표를 조회하기 전에 rows를 먼저 닫는다.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query reports: %w", err)
	}
	return out, nil
}

func queryInterfaces(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.InterfaceRow, error) {
	query := `SELECT observed_at, node, iface,
		rx_bytes, tx_bytes, rx_bps, tx_bps, rx_errors, tx_errors, rx_drops, tx_drops
		FROM interfaces ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query interfaces: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.InterfaceRow
	for rows.Next() {
		var (
			obsNS                                int64
			node, iface                          string
			rxBytes, txBytes                     sql.NullInt64
			rxBps, txBps                         sql.NullFloat64
			rxErrors, txErrors, rxDrops, txDrops sql.NullInt64
		)
		if err := rows.Scan(
			&obsNS, &node, &iface,
			&rxBytes, &txBytes, &rxBps, &txBps, &rxErrors, &txErrors, &rxDrops, &txDrops,
		); err != nil {
			return nil, fmt.Errorf("query interfaces: %w", err)
		}
		out = append(out, &detpb.InterfaceRow{
			ObservedAt: nsToTimestamp(obsNS),
			Node:       node,
			Iface:      iface,
			RxBytes:    nullUint64(rxBytes),
			TxBytes:    nullUint64(txBytes),
			RxBps:      nullFloat64(rxBps),
			TxBps:      nullFloat64(txBps),
			RxErrors:   nullUint64(rxErrors),
			TxErrors:   nullUint64(txErrors),
			RxDrops:    nullUint64(rxDrops),
			TxDrops:    nullUint64(txDrops),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query interfaces: %w", err)
	}
	// 연결을 1개만 쓰므로 다음 표를 조회하기 전에 rows를 먼저 닫는다.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query interfaces: %w", err)
	}
	return out, nil
}

func queryPods(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.PodRow, error) {
	query := `SELECT observed_at, node, namespace, pod, pod_uid, service, workload, phase,
		ready, restarts, rx_bytes, tx_bytes, rx_bps, tx_bps
		FROM pods ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query pods: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.PodRow
	for rows.Next() {
		var (
			obsNS                                              int64
			node, namespace, pod, podUID, svc, workload, phase string
			ready, restarts                                    int64
			rxBytes, txBytes                                   sql.NullInt64
			rxBps, txBps                                       sql.NullFloat64
		)
		if err := rows.Scan(
			&obsNS, &node, &namespace, &pod, &podUID, &svc, &workload, &phase,
			&ready, &restarts, &rxBytes, &txBytes, &rxBps, &txBps,
		); err != nil {
			return nil, fmt.Errorf("query pods: %w", err)
		}
		out = append(out, &detpb.PodRow{
			ObservedAt: nsToTimestamp(obsNS),
			Node:       node,
			Namespace:  namespace,
			Pod:        pod,
			PodUid:     podUID,
			Service:    svc,
			Workload:   workload,
			Phase:      phase,
			Ready:      ready != 0,
			Restarts:   uint32(restarts),
			RxBytes:    nullUint64(rxBytes),
			TxBytes:    nullUint64(txBytes),
			RxBps:      nullFloat64(rxBps),
			TxBps:      nullFloat64(txBps),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query pods: %w", err)
	}
	// 연결을 1개만 쓰므로 다음 표를 조회하기 전에 rows를 먼저 닫는다.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query pods: %w", err)
	}
	return out, nil
}

func queryContainers(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.ContainerRow, error) {
	query := `SELECT observed_at, node, namespace, pod, service, name, container_id,
		cpu_millicores, memory_bytes
		FROM containers ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query containers: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.ContainerRow
	for rows.Next() {
		var (
			obsNS                                        int64
			node, namespace, pod, svc, name, containerID string
			cpuMillicores                                sql.NullFloat64
			memBytes                                     sql.NullInt64
		)
		if err := rows.Scan(
			&obsNS, &node, &namespace, &pod, &svc, &name, &containerID,
			&cpuMillicores, &memBytes,
		); err != nil {
			return nil, fmt.Errorf("query containers: %w", err)
		}
		out = append(out, &detpb.ContainerRow{
			ObservedAt:    nsToTimestamp(obsNS),
			Node:          node,
			Namespace:     namespace,
			Pod:           pod,
			Service:       svc,
			Name:          name,
			ContainerId:   containerID,
			CpuMillicores: nullFloat64(cpuMillicores),
			MemoryBytes:   nullUint64(memBytes),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query containers: %w", err)
	}
	// 연결을 1개만 쓰므로 다음 표를 조회하기 전에 rows를 먼저 닫는다.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query containers: %w", err)
	}
	return out, nil
}

func queryProbes(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.ProbeRow, error) {
	query := `SELECT observed_at, node, target_pod, service, source,
		protocol, address, result, latency_ms, http_status
		FROM probes ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query probes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.ProbeRow
	for rows.Next() {
		var (
			obsNS                        int64
			node, targetPod, svc, source string
			protocol                     sql.NullInt64
			address                      sql.NullString
			result                       int64
			latencyMs                    sql.NullFloat64
			httpStatus                   sql.NullInt64
		)
		if err := rows.Scan(
			&obsNS, &node, &targetPod, &svc, &source,
			&protocol, &address, &result, &latencyMs, &httpStatus,
		); err != nil {
			return nil, fmt.Errorf("query probes: %w", err)
		}
		out = append(out, &detpb.ProbeRow{
			ObservedAt: nsToTimestamp(obsNS),
			Node:       node,
			TargetPod:  targetPod,
			Service:    svc,
			Source:     source,
			Protocol:   nullProtocol(protocol),
			Address:    nullString(address),
			Result:     pb.ProbeResult(result),
			LatencyMs:  nullFloat64(latencyMs),
			HttpStatus: nullUint32(httpStatus),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query probes: %w", err)
	}
	// 연결을 1개만 쓰므로 다음 표를 조회하기 전에 rows를 먼저 닫는다.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query probes: %w", err)
	}
	return out, nil
}

func queryNodeProbes(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.NodeProbeRow, error) {
	query := `SELECT observed_at, node, target_node, target_agent_pod, address,
		tcp_result, tcp_latency_ms, grpc_result, grpc_latency_ms
		FROM node_probes ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query node_probes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.NodeProbeRow
	for rows.Next() {
		var (
			obsNS                                     int64
			node, targetNode, targetAgentPod, address string
			tcpResult                                 int64
			tcpLatencyMs                              sql.NullFloat64
			grpcResult                                sql.NullInt64
			grpcLatencyMs                             sql.NullFloat64
		)
		if err := rows.Scan(
			&obsNS, &node, &targetNode, &targetAgentPod, &address,
			&tcpResult, &tcpLatencyMs, &grpcResult, &grpcLatencyMs,
		); err != nil {
			return nil, fmt.Errorf("query node_probes: %w", err)
		}
		out = append(out, &detpb.NodeProbeRow{
			ObservedAt:     nsToTimestamp(obsNS),
			Node:           node,
			TargetNode:     targetNode,
			TargetAgentPod: targetAgentPod,
			Address:        address,
			TcpResult:      pb.ProbeResult(tcpResult),
			TcpLatencyMs:   nullFloat64(tcpLatencyMs),
			GrpcResult:     nullProbeResult(grpcResult),
			GrpcLatencyMs:  nullFloat64(grpcLatencyMs),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query node_probes: %w", err)
	}
	// 연결을 1개만 쓰므로 다음 표를 조회하기 전에 rows를 먼저 닫는다.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query node_probes: %w", err)
	}
	return out, nil
}

func queryMissing(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.MissingRow, error) {
	query := `SELECT observed_at, node, source, target, field, reason
		FROM missing ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query missing: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.MissingRow
	for rows.Next() {
		var (
			obsNS               int64
			node, target, field string
			source, reason      int64
		)
		if err := rows.Scan(&obsNS, &node, &source, &target, &field, &reason); err != nil {
			return nil, fmt.Errorf("query missing: %w", err)
		}
		out = append(out, &detpb.MissingRow{
			ObservedAt: nsToTimestamp(obsNS),
			Node:       node,
			Source:     pb.MissingSource(source),
			Target:     target,
			Field:      field,
			Reason:     pb.MissingReason(reason),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query missing: %w", err)
	}
	// 연결을 1개만 쓰므로 다음 표를 조회하기 전에 rows를 먼저 닫는다.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query missing: %w", err)
	}
	return out, nil
}

func queryHeartbeats(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.HeartbeatRow, error) {
	query := `SELECT received_at, agent_id, node, seq, started_at, sent_at, send_failures, dropped_reports
		FROM heartbeats ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query heartbeats: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.HeartbeatRow
	for rows.Next() {
		var (
			recNS, seq, startedNS, sentNS, sendFailures, droppedReports int64
			agentID, node                                               string
		)
		if err := rows.Scan(
			&recNS, &agentID, &node, &seq, &startedNS, &sentNS, &sendFailures, &droppedReports,
		); err != nil {
			return nil, fmt.Errorf("query heartbeats: %w", err)
		}
		out = append(out, &detpb.HeartbeatRow{
			ReceivedAt:     nsToTimestamp(recNS),
			AgentId:        agentID,
			Node:           node,
			Seq:            uint64(seq),
			StartedAt:      nsToTimestamp(startedNS),
			SentAt:         nsToTimestamp(sentNS),
			SendFailures:   uint64(sendFailures),
			DroppedReports: uint64(droppedReports),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query heartbeats: %w", err)
	}
	// 연결을 1개만 쓰므로 트랜잭션을 마치기 전에 rows를 닫는다.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query heartbeats: %w", err)
	}
	return out, nil
}

func nsToTimestamp(ns int64) *timestamppb.Timestamp {
	return timestamppb.New(time.Unix(0, ns).UTC())
}

// SQLite NULL(Valid == false)을 Go optional 포인터 nil로 바꾼다.
func nullUint64(v sql.NullInt64) *uint64 {
	if !v.Valid {
		return nil
	}
	x := uint64(v.Int64)
	return &x
}

func nullUint32(v sql.NullInt64) *uint32 {
	if !v.Valid {
		return nil
	}
	x := uint32(v.Int64)
	return &x
}

func nullFloat64(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	x := v.Float64
	return &x
}

func nullString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	x := v.String
	return &x
}

func nullProtocol(v sql.NullInt64) *pb.ProbeProtocol {
	if !v.Valid {
		return nil
	}
	x := pb.ProbeProtocol(v.Int64)
	return &x
}

func nullProbeResult(v sql.NullInt64) *pb.ProbeResult {
	if !v.Valid {
		return nil
	}
	x := pb.ProbeResult(v.Int64)
	return &x
}
