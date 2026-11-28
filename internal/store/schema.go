// 이 파일은 SQLite에 생성할 8개 테이블과 기준 시각 색인을 정의한다.
package store

// schemaStatements는 JOIN 없이 바로 조회할 수 있는 평평한 표 8개와 기준 시각 색인을 만든다.
// 보고 계열 7개 표는 observed_at에, heartbeats 표는 received_at에 색인을 둔다.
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
}
