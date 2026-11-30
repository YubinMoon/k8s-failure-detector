// 이 파일은 서비스 연결 지도용 연결 보고를 저장하고 조회한다.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	pb "github.com/YubinMoon/k8s-failure-detector/proto/agent"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// SaveConnectionReport는 연결 보고 1건을 세 표에 하나의 트랜잭션으로 저장한다.
// 연결 보고는 다시 보내지 않아 순번이 없으므로 중복 검사는 하지 않는다.
func (s *Store) SaveConnectionReport(ctx context.Context, r *pb.ConnectionReport) error {
	if r == nil {
		return errors.New("connection report is nil")
	}
	if r.ObservedAt == nil {
		return errors.New("connection report observed_at is nil")
	}
	obsNS := r.ObservedAt.AsTime().UTC().UnixNano()

	// 연결이 1개뿐이므로 트랜잭션 안에서는 s.db가 아니라 tx만 사용해야 교착 상태가 나지 않는다.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save connection report tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 연결도 missing도 없는 보고라도 "이 시각에 보고가 왔다"는 기록은 남긴다.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO connection_reports (observed_at, node, agent_id) VALUES (?, ?, ?)`,
		obsNS, r.Node, r.AgentId,
	); err != nil {
		return fmt.Errorf("insert connection report: %w", err)
	}
	if err := insertConnectionsTx(ctx, tx, obsNS, r.Node, r.Connections); err != nil {
		return err
	}
	if err := insertMissingTx(ctx, tx, "connection_missing", obsNS, r.Node, r.Missing); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit save connection report tx: %w", err)
	}
	return nil
}

// insertConnectionsTx는 연결 행에 보고의 node와 observed_at을 복사해 저장한다.
func insertConnectionsTx(ctx context.Context, tx *sql.Tx, obsNS int64, node string, conns []*pb.Connection) error {
	for _, c := range conns {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO connections (
				observed_at, node, namespace, pod, service,
				remote, remote_namespace, remote_service,
				established, connecting, retransmitting, rtt_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			obsNS, node, c.Namespace, c.Pod, c.Service,
			c.Remote, c.RemoteNamespace, c.RemoteService,
			int64(c.Established), int64(c.Connecting), int64(c.Retransmitting), optFloat64(c.RttMs),
		)
		if err != nil {
			return fmt.Errorf("insert connection %s/%s -> %s: %w", c.Namespace, c.Pod, c.Remote, err)
		}
	}
	return nil
}

// QueryConnections는 단일 읽기 트랜잭션으로 연결 표 3개를 조회해 같은 시점의 스냅샷을 반환한다.
// 조회 구간은 Query와 같이 [from, to)이며, to가 nil이면 from 이상 전체를 읽는다.
func (s *Store) QueryConnections(ctx context.Context, from time.Time, to *time.Time) (*detpb.QueryConnectionsResponse, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin read tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	cond, args := queryCondition("observed_at", from, to)

	reports, err := queryConnectionReports(ctx, tx, cond, args)
	if err != nil {
		return nil, err
	}
	connections, err := queryConnectionRows(ctx, tx, cond, args)
	if err != nil {
		return nil, err
	}
	missing, err := queryMissing(ctx, tx, "connection_missing", cond, args)
	if err != nil {
		return nil, err
	}

	return &detpb.QueryConnectionsResponse{
		Reports:     reports,
		Connections: connections,
		Missing:     missing,
	}, nil
}

func queryConnectionReports(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.ConnectionReportRow, error) {
	query := `SELECT observed_at, node, agent_id FROM connection_reports ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query connection_reports: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.ConnectionReportRow
	for rows.Next() {
		var (
			obsNS         int64
			node, agentID string
		)
		if err := rows.Scan(&obsNS, &node, &agentID); err != nil {
			return nil, fmt.Errorf("query connection_reports: %w", err)
		}
		out = append(out, &detpb.ConnectionReportRow{
			ObservedAt: nsToTimestamp(obsNS),
			Node:       node,
			AgentId:    agentID,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query connection_reports: %w", err)
	}
	// 연결을 1개만 쓰므로 다음 표를 조회하기 전에 rows를 먼저 닫는다.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query connection_reports: %w", err)
	}
	return out, nil
}

func queryConnectionRows(ctx context.Context, tx *sql.Tx, cond string, args []any) ([]*detpb.ConnectionRow, error) {
	query := `SELECT observed_at, node, namespace, pod, service,
		remote, remote_namespace, remote_service,
		established, connecting, retransmitting, rtt_ms
		FROM connections ` + cond

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query connections: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []*detpb.ConnectionRow
	for rows.Next() {
		var (
			obsNS                                   int64
			node, namespace, pod, svc               string
			remote, remoteNamespace, remoteService  string
			established, connecting, retransmitting int64
			rttMs                                   sql.NullFloat64
		)
		if err := rows.Scan(
			&obsNS, &node, &namespace, &pod, &svc,
			&remote, &remoteNamespace, &remoteService,
			&established, &connecting, &retransmitting, &rttMs,
		); err != nil {
			return nil, fmt.Errorf("query connections: %w", err)
		}
		out = append(out, &detpb.ConnectionRow{
			ObservedAt:      nsToTimestamp(obsNS),
			Node:            node,
			Namespace:       namespace,
			Pod:             pod,
			Service:         svc,
			Remote:          remote,
			RemoteNamespace: remoteNamespace,
			RemoteService:   remoteService,
			Established:     uint32(established),
			Connecting:      uint32(connecting),
			Retransmitting:  uint32(retransmitting),
			RttMs:           nullFloat64(rttMs),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query connections: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("query connections: %w", err)
	}
	return out, nil
}
