// Package store는 정규화된 메트릭 보고와 하트비트를 단일 SQLite 데이터베이스에 저장하고 조회한다.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
)

// Store는 SQLite 연결을 감싸 메트릭 보고와 하트비트를 저장·조회한다.
type Store struct {
	db *sql.DB
}

// retentionTables는 보존 기간 삭제 시 사용할 테이블 이름과 기준 시각 컬럼 목록이다.
var retentionTables = []struct {
	name  string
	tsCol string
}{
	{"reports", "observed_at"},
	{"interfaces", "observed_at"},
	{"pods", "observed_at"},
	{"containers", "observed_at"},
	{"probes", "observed_at"},
	{"node_probes", "observed_at"},
	{"missing", "observed_at"},
	{"heartbeats", "received_at"},
	{"connection_reports", "observed_at"},
	{"connections", "observed_at"},
	{"connection_missing", "observed_at"},
}

// Open은 path의 SQLite 데이터베이스를 연결 1개로 열고 테이블과 색인을 초기화한다.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	// 연결을 1개로 제한해 쓰기와 읽기를 순서대로 처리하고 SQLite 잠금 충돌(SQLITE_BUSY)을 막는다.
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite %q: %w", path, err)
	}

	for _, stmt := range schemaStatements {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("init schema: %w", err)
		}
	}

	return &Store{db: db}, nil
}

// Close는 SQLite 데이터베이스 연결을 닫는다.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// SaveReports는 보고 배치를 하나의 트랜잭션으로 저장하며, 중복 보고와 딸린 행은 건너뛴다.
func (s *Store) SaveReports(ctx context.Context, reports []*pb.Report, receivedAt time.Time) error {
	if len(reports) == 0 {
		return nil
	}

	receivedNS := receivedAt.UTC().UnixNano()

	// 배치 전체를 원자적으로 반영·롤백하기 위해 트랜잭션 1개로 묶는다.
	// 연결이 1개뿐이므로 트랜잭션 안에서는 s.db가 아니라 tx만 사용해야 교착 상태가 나지 않는다.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save reports tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, r := range reports {
		if err := insertReportTx(ctx, tx, r, receivedNS); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit save reports tx: %w", err)
	}
	return nil
}

func insertReportTx(ctx context.Context, tx *sql.Tx, r *pb.Report, receivedNS int64) error {
	if r == nil {
		return errors.New("report is nil")
	}
	if r.ObservedAt == nil {
		return errors.New("report observed_at is nil")
	}
	obsNS := r.ObservedAt.AsTime().UTC().UnixNano()

	var cpuPct, memPct any
	var cpuCores, memBytes, memTotal any
	if nm := r.NodeMetrics; nm != nil {
		cpuPct = optFloat64(nm.CpuPercent)
		cpuCores = optUint32(nm.CpuCores)
		memBytes = optUint64(nm.MemoryBytes)
		memTotal = optUint64(nm.MemoryTotalBytes)
		memPct = optFloat64(nm.MemoryPercent)
	}

	// ON CONFLICT DO NOTHING으로 같은 (agent_id, seq, observed_at) 중복 보고를 무시한다.
	res, err := tx.ExecContext(ctx, `
		INSERT INTO reports (
			agent_id, node, seq, observed_at, received_at,
			cpu_percent, cpu_cores, memory_bytes, memory_total_bytes, memory_percent
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(agent_id, seq, observed_at) DO NOTHING`,
		r.AgentId, r.Node, int64(r.Seq), obsNS, receivedNS,
		cpuPct, cpuCores, memBytes, memTotal, memPct,
	)
	if err != nil {
		return fmt.Errorf("insert report: %w", err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("report rows affected: %w", err)
	}
	// 중복 보고로 삽입된 행이 없으면(RowsAffected() == 0) 딸린 표들도 넣지 않고 건너뛴다.
	if affected == 0 {
		return nil
	}

	if r.NodeMetrics != nil {
		if err := insertInterfacesTx(ctx, tx, obsNS, r.Node, r.NodeMetrics.Network); err != nil {
			return err
		}
	}
	if err := insertPodsAndContainersTx(ctx, tx, obsNS, r.Node, r.Pods); err != nil {
		return err
	}
	if err := insertProbesTx(ctx, tx, obsNS, r.Node, r.Probes); err != nil {
		return err
	}
	if err := insertNodeProbesTx(ctx, tx, obsNS, r.Node, r.NodeProbes); err != nil {
		return err
	}
	return insertMissingTx(ctx, tx, "missing", obsNS, r.Node, r.Missing)
}

func insertInterfacesTx(ctx context.Context, tx *sql.Tx, obsNS int64, node string, ifaces []*pb.InterfaceMetrics) error {
	for _, iface := range ifaces {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO interfaces (
				observed_at, node, iface,
				rx_bytes, tx_bytes, rx_bps, tx_bps,
				rx_errors, tx_errors, rx_drops, tx_drops
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			obsNS, node, iface.Iface,
			optUint64(iface.RxBytes), optUint64(iface.TxBytes), optFloat64(iface.RxBps), optFloat64(iface.TxBps),
			optUint64(iface.RxErrors), optUint64(iface.TxErrors), optUint64(iface.RxDrops), optUint64(iface.TxDrops),
		)
		if err != nil {
			return fmt.Errorf("insert interface %q: %w", iface.Iface, err)
		}
	}
	return nil
}

func insertPodsAndContainersTx(ctx context.Context, tx *sql.Tx, obsNS int64, node string, pods []*pb.PodMetrics) error {
	for _, p := range pods {
		ready := 0
		if p.Ready {
			ready = 1
		}

		var rxBytes, txBytes, rxBps, txBps any
		if p.Network != nil {
			rxBytes = optUint64(p.Network.RxBytes)
			txBytes = optUint64(p.Network.TxBytes)
			rxBps = optFloat64(p.Network.RxBps)
			txBps = optFloat64(p.Network.TxBps)
		}

		_, err := tx.ExecContext(ctx, `
			INSERT INTO pods (
				observed_at, node, namespace, pod, pod_uid,
				service, workload, phase, ready, restarts,
				rx_bytes, tx_bytes, rx_bps, tx_bps
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			obsNS, node, p.Namespace, p.Pod, p.PodUid,
			p.Service, p.Workload, p.Phase, ready, int64(p.Restarts),
			rxBytes, txBytes, rxBps, txBps,
		)
		if err != nil {
			return fmt.Errorf("insert pod %s/%s: %w", p.Namespace, p.Pod, err)
		}

		for _, c := range p.Containers {
			_, err := tx.ExecContext(ctx, `
				INSERT INTO containers (
					observed_at, node, namespace, pod, service,
					name, container_id, cpu_millicores, memory_bytes, cpu_limit_millicores
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				obsNS, node, p.Namespace, p.Pod, p.Service,
				c.Name, c.ContainerId, optFloat64(c.CpuMillicores), optUint64(c.MemoryBytes), optFloat64(c.CpuLimitMillicores),
			)
			if err != nil {
				return fmt.Errorf("insert container %s/%s/%s: %w", p.Namespace, p.Pod, c.Name, err)
			}
		}
	}
	return nil
}

func insertProbesTx(ctx context.Context, tx *sql.Tx, obsNS int64, node string, probes []*pb.Probe) error {
	for _, pr := range probes {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO probes (
				observed_at, node, target_pod, service, source,
				protocol, address, result, latency_ms, http_status
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			obsNS, node, pr.TargetPod, pr.Service, pr.Source,
			optProtocol(pr.Protocol), optString(pr.Address), int64(pr.Result), optFloat64(pr.LatencyMs), optUint32(pr.HttpStatus),
		)
		if err != nil {
			return fmt.Errorf("insert probe %q: %w", pr.TargetPod, err)
		}
	}
	return nil
}

func insertNodeProbesTx(ctx context.Context, tx *sql.Tx, obsNS int64, node string, nodeProbes []*pb.NodeProbe) error {
	for _, np := range nodeProbes {
		if np.Tcp == nil {
			return fmt.Errorf("node_probe %q tcp is nil", np.TargetNode)
		}

		var grpcResult, grpcLatency any
		if np.Grpc != nil {
			grpcResult = int64(np.Grpc.Result)
			grpcLatency = optFloat64(np.Grpc.LatencyMs)
		}

		_, err := tx.ExecContext(ctx, `
			INSERT INTO node_probes (
				observed_at, node, target_node, target_agent_pod, address,
				tcp_result, tcp_latency_ms, grpc_result, grpc_latency_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			obsNS, node, np.TargetNode, np.TargetAgentPod, np.Address,
			int64(np.Tcp.Result), optFloat64(np.Tcp.LatencyMs), grpcResult, grpcLatency,
		)
		if err != nil {
			return fmt.Errorf("insert node_probe %q: %w", np.TargetNode, err)
		}
	}
	return nil
}

// insertMissingTx는 누락 기록을 table에 넣는다.
// table은 열 구성이 같은 "missing" 또는 "connection_missing"이며, 코드에 적은 상수만 넘긴다.
func insertMissingTx(ctx context.Context, tx *sql.Tx, table string, obsNS int64, node string, missing []*pb.Missing) error {
	query := "INSERT INTO " + table + " (observed_at, node, source, target, field, reason) VALUES (?, ?, ?, ?, ?, ?)"
	for _, m := range missing {
		_, err := tx.ExecContext(ctx, query,
			obsNS, node, int64(m.Source), m.Target, m.Field, int64(m.Reason),
		)
		if err != nil {
			return fmt.Errorf("insert %s %q/%q: %w", table, m.Target, m.Field, err)
		}
	}
	return nil
}

// SaveHeartbeat는 하트비트 1건을 저장하며, (agent_id, started_at, seq)가 중복되면 무시한다.
func (s *Store) SaveHeartbeat(ctx context.Context, hb *pb.Heartbeat, receivedAt time.Time) error {
	if hb == nil {
		return errors.New("heartbeat is nil")
	}
	if hb.StartedAt == nil || hb.SentAt == nil {
		return errors.New("heartbeat timestamp is nil")
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO heartbeats (
			received_at, agent_id, node, seq,
			started_at, sent_at, send_failures, dropped_reports
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(agent_id, started_at, seq) DO NOTHING`,
		receivedAt.UTC().UnixNano(),
		hb.AgentId,
		hb.Node,
		int64(hb.Seq),
		hb.StartedAt.AsTime().UTC().UnixNano(),
		hb.SentAt.AsTime().UTC().UnixNano(),
		int64(hb.SendFailures),
		int64(hb.DroppedReports),
	)
	if err != nil {
		return fmt.Errorf("insert heartbeat: %w", err)
	}
	return nil
}

// DeleteExpired는 cutoff 이전 행을 retentionTables의 모든 테이블에서 하나의 트랜잭션으로 삭제한다.
// heartbeats만 received_at을, 나머지 표는 observed_at을 기준 시각으로 사용한다.
func (s *Store) DeleteExpired(ctx context.Context, cutoff time.Time) error {
	cutoffNS := cutoff.UTC().UnixNano()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete expired tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, tbl := range retentionTables {
		query := "DELETE FROM " + tbl.name + " WHERE " + tbl.tsCol + " < ?"
		if _, err := tx.ExecContext(ctx, query, cutoffNS); err != nil {
			return fmt.Errorf("delete expired from %s: %w", tbl.name, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit delete expired tx: %w", err)
	}
	return nil
}

// 선택적 포인터가 nil이면 SQL NULL을, 값이 있으면 SQLite 바인딩용 값을 돌려준다.
func optUint64(p *uint64) any {
	if p == nil {
		return nil
	}
	return int64(*p)
}

func optUint32(p *uint32) any {
	if p == nil {
		return nil
	}
	return int64(*p)
}

func optFloat64(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func optString(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func optProtocol(p *pb.ProbeProtocol) any {
	if p == nil {
		return nil
	}
	return int64(*p)
}
