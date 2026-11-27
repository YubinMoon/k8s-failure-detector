package config

import (
	"errors"
	"strings"
	"time"
)

// CollectorConfig는 Metrics Collector의 실행 설정이다.
type CollectorConfig struct {
	GRPCPort  int           // gRPC 수신 포트 (기본값: 9000, 허용: 1~65535)
	DBPath    string        // SQLite DB 파일 경로 (기본값: "/data/collector.db", 빈 문자열·공백 불가)
	Retention time.Duration // 수집 데이터 보존 기간 (기본값: 24h, 허용: 1m~720h)
}

// LoadCollector는 lookup(운영에서는 os.LookupEnv)으로 환경 변수를 읽어 기본값을 적용하고 검증한다.
// os.Getenv 대신 os.LookupEnv 시그니처를 쓰는 이유는 환경 변수가 "아예 없는 경우"(ok=false, 기본값 사용)와
// DB_PATH=""처럼 "빈 값으로 설정된 경우"(ok=true, 오류 처리)를 구분하기 위함이다.
// 잘못된 항목은 모두 모아 하나의 error로 돌려준다.
func LoadCollector(lookup func(string) (string, bool)) (CollectorConfig, error) {
	// 기존 숫자/시간 파서(loader)는 빈 문자열일 때 기본값을 반환하므로 lookup을 감싸 재사용한다.
	l := &loader{getenv: func(k string) string {
		v, _ := lookup(k)
		return v
	}}

	// DB_PATH는 미설정 시 기본 경로를 쓰고, 설정되어 있으면 공백·빈 값을 허용하지 않는다.
	dbPath := "/data/collector.db"
	if v, ok := lookup("DB_PATH"); ok {
		l.check(strings.TrimSpace(v) != "", "DB_PATH", "비어 있으면 안 된다")
		dbPath = v
	}

	c := CollectorConfig{
		GRPCPort:  l.num("GRPC_PORT", 9000),
		DBPath:    dbPath,
		Retention: l.dur("RETENTION", 24*time.Hour),
	}

	// 포트와 보존 기간의 허용 범위를 검증한다.
	l.check(c.GRPCPort >= 1 && c.GRPCPort <= 65535, "GRPC_PORT", "1~65535")
	l.check(c.Retention >= time.Minute && c.Retention <= 720*time.Hour, "RETENTION", "1m~720h")
	return c, errors.Join(l.errs...)
}
