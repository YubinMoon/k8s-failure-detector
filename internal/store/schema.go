// 이 파일은 SQLite에 생성할 11개 테이블(기본 8개, 연결 지도용 3개)과 기준 시각 색인을 정의한다.
package store

// schemaStatements는 JOIN 없이 바로 조회할 수 있는 평평한 표 11개와 기준 시각 색인을 만든다.
// heartbeats 표는 received_at에, 나머지 10개 표는 observed_at에 색인을 둔다.
var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS reports (
		agent_id TEXT NOT NULL,
		node TEXT NOT NULL,
		seq INTEGER NOT NULL,
		observed_at INTEGER NOT NULL,
		received_at INTEGER NOT NULL,
		cpu_percent REAL,
		cpu_cores INTEGER,
		memory_bytes INTEGER,
		memory_total_bytes INTEGER,
		memory_percent REAL,
		UNIQUE(agent_id, seq, observed_at)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_reports_observed_at ON reports(observed_at)`,

	`CREATE TABLE IF NOT EXISTS interfaces (
		observed_at INTEGER NOT NULL,
		node TEXT NOT NULL,
		iface TEXT NOT NULL,
		rx_bytes INTEGER,
		tx_bytes INTEGER,
		rx_bps REAL,
		tx_bps REAL,
		rx_errors INTEGER,
		tx_errors INTEGER,
		rx_drops INTEGER,
		tx_drops INTEGER
	)`,
	`CREATE INDEX IF NOT EXISTS idx_interfaces_observed_at ON interfaces(observed_at)`,

	`CREATE TABLE IF NOT EXISTS pods (
		observed_at INTEGER NOT NULL,
		node TEXT NOT NULL,
		namespace TEXT NOT NULL,
		pod TEXT NOT NULL,
		pod_uid TEXT NOT NULL,
		service TEXT NOT NULL,
		workload TEXT NOT NULL,
		phase TEXT NOT NULL,
		ready INTEGER NOT NULL,
		restarts INTEGER NOT NULL,
		rx_bytes INTEGER,
		tx_bytes INTEGER,
		rx_bps REAL,
		tx_bps REAL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_pods_observed_at ON pods(observed_at)`,

	`CREATE TABLE IF NOT EXISTS containers (
		observed_at INTEGER NOT NULL,
		node TEXT NOT NULL,
		namespace TEXT NOT NULL,
		pod TEXT NOT NULL,
		service TEXT NOT NULL,
		name TEXT NOT NULL,
		container_id TEXT NOT NULL,
		cpu_millicores REAL,
		memory_bytes INTEGER,
		cpu_limit_millicores REAL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_containers_observed_at ON containers(observed_at)`,

	`CREATE TABLE IF NOT EXISTS probes (
		observed_at INTEGER NOT NULL,
		node TEXT NOT NULL,
		target_pod TEXT NOT NULL,
		service TEXT NOT NULL,
		source TEXT NOT NULL,
		protocol INTEGER,
		address TEXT,
		result INTEGER NOT NULL,
		latency_ms REAL,
		http_status INTEGER
	)`,
	`CREATE INDEX IF NOT EXISTS idx_probes_observed_at ON probes(observed_at)`,

	`CREATE TABLE IF NOT EXISTS node_probes (
		observed_at INTEGER NOT NULL,
		node TEXT NOT NULL,
		target_node TEXT NOT NULL,
		target_agent_pod TEXT NOT NULL,
		address TEXT NOT NULL,
		tcp_result INTEGER NOT NULL,
		tcp_latency_ms REAL,
		grpc_result INTEGER,
		grpc_latency_ms REAL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_node_probes_observed_at ON node_probes(observed_at)`,

	`CREATE TABLE IF NOT EXISTS missing (
		observed_at INTEGER NOT NULL,
		node TEXT NOT NULL,
		source INTEGER NOT NULL,
		target TEXT NOT NULL,
		field TEXT NOT NULL,
		reason INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_missing_observed_at ON missing(observed_at)`,

	`CREATE TABLE IF NOT EXISTS heartbeats (
		received_at INTEGER NOT NULL,
		agent_id TEXT NOT NULL,
		node TEXT NOT NULL,
		seq INTEGER NOT NULL,
		started_at INTEGER NOT NULL,
		sent_at INTEGER NOT NULL,
		send_failures INTEGER NOT NULL,
		dropped_reports INTEGER NOT NULL,
		UNIQUE(agent_id, started_at, seq)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_heartbeats_received_at ON heartbeats(received_at)`,

	// 아래 3개는 서비스 연결 지도용 표다. 기존 Query 응답에 섞이지 않도록 missing도 따로 둔다.
	// connection_reports는 연결·missing이 없는 주기도 남겨 노드의 마지막 연결 보고 시각을 알 수 있게 한다.
	`CREATE TABLE IF NOT EXISTS connection_reports (
		observed_at INTEGER NOT NULL,
		node TEXT NOT NULL,
		agent_id TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_connection_reports_observed_at ON connection_reports(observed_at)`,

	`CREATE TABLE IF NOT EXISTS connections (
		observed_at INTEGER NOT NULL,
		node TEXT NOT NULL,
		namespace TEXT NOT NULL,
		pod TEXT NOT NULL,
		service TEXT NOT NULL,
		remote TEXT NOT NULL,
		remote_namespace TEXT NOT NULL,
		remote_service TEXT NOT NULL,
		established INTEGER NOT NULL,
		connecting INTEGER NOT NULL,
		retransmitting INTEGER NOT NULL,
		rtt_ms REAL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_connections_observed_at ON connections(observed_at)`,

	`CREATE TABLE IF NOT EXISTS connection_missing (
		observed_at INTEGER NOT NULL,
		node TEXT NOT NULL,
		source INTEGER NOT NULL,
		target TEXT NOT NULL,
		field TEXT NOT NULL,
		reason INTEGER NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_connection_missing_observed_at ON connection_missing(observed_at)`,
}
