package config

import (
	"strings"
	"testing"
	"time"
)

// mapLookup은 테스트용 map을 os.LookupEnv와 같은 시그니처의 함수로 감싼다.
func mapLookup(env map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
}

// TestLoadCollectorDefaults는 환경 변수가 없을 때 모든 설정이 기본값으로 채워지는지 검증한다.
func TestLoadCollectorDefaults(t *testing.T) {
	got, err := LoadCollector(mapLookup(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := CollectorConfig{
		GRPCPort:  9000,
		DBPath:    "/data/collector.db",
		Retention: 24 * time.Hour,
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// TestLoadCollectorValid는 유효한 경계값·기본값·빈 문자열 폴백이 정상 동작하는지 검증한다.
func TestLoadCollectorValid(t *testing.T) {
	defaults := CollectorConfig{
		GRPCPort:  9000,
		DBPath:    "/data/collector.db",
		Retention: 24 * time.Hour,
	}
	withPort := func(port int) CollectorConfig {
		c := defaults
		c.GRPCPort = port
		return c
	}
	withDBPath := func(path string) CollectorConfig {
		c := defaults
		c.DBPath = path
		return c
	}
	withRetention := func(d time.Duration) CollectorConfig {
		c := defaults
		c.Retention = d
		return c
	}

	tests := []struct {
		name string
		env  map[string]string
		want CollectorConfig
	}{
		{"GRPC_PORT 하한", map[string]string{"GRPC_PORT": "1"}, withPort(1)},
		{"GRPC_PORT 기본값", map[string]string{"GRPC_PORT": "9000"}, withPort(9000)},
		{"GRPC_PORT 상한", map[string]string{"GRPC_PORT": "65535"}, withPort(65535)},
		{"GRPC_PORT 빈 문자열 폴백", map[string]string{"GRPC_PORT": ""}, defaults},
		{"DB_PATH 절대 경로", map[string]string{"DB_PATH": "/tmp/test.db"}, withDBPath("/tmp/test.db")},
		{"DB_PATH 상대 경로", map[string]string{"DB_PATH": "./local.db"}, withDBPath("./local.db")},
		{"RETENTION 하한", map[string]string{"RETENTION": "1m"}, withRetention(time.Minute)},
		{"RETENTION 기본값", map[string]string{"RETENTION": "24h"}, withRetention(24 * time.Hour)},
		{"RETENTION 상한", map[string]string{"RETENTION": "720h"}, withRetention(720 * time.Hour)},
		{"RETENTION 빈 문자열 폴백", map[string]string{"RETENTION": ""}, defaults},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := LoadCollector(mapLookup(tt.env))
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestLoadCollectorInvalid는 잘못된 설정값과 복수 오류 동시 보고가 기대대로 동작하는지 검증한다.
func TestLoadCollectorInvalid(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want []string // 오류 메시지에 포함되어야 하는 환경 변수 이름
	}{
		{"GRPC_PORT 0", map[string]string{"GRPC_PORT": "0"}, []string{"GRPC_PORT"}},
		{"GRPC_PORT 음수", map[string]string{"GRPC_PORT": "-1"}, []string{"GRPC_PORT"}},
		{"GRPC_PORT 상한 초과", map[string]string{"GRPC_PORT": "65536"}, []string{"GRPC_PORT"}},
		{"GRPC_PORT 문자열", map[string]string{"GRPC_PORT": "abc"}, []string{"GRPC_PORT"}},
		{"GRPC_PORT 실수", map[string]string{"GRPC_PORT": "9000.5"}, []string{"GRPC_PORT"}},
		{"DB_PATH 빈 문자열", map[string]string{"DB_PATH": ""}, []string{"DB_PATH"}},
		{"DB_PATH 공백", map[string]string{"DB_PATH": "   "}, []string{"DB_PATH"}},
		{"RETENTION 하한 미만", map[string]string{"RETENTION": "59s"}, []string{"RETENTION"}},
		{"RETENTION 0", map[string]string{"RETENTION": "0s"}, []string{"RETENTION"}},
		{"RETENTION 음수", map[string]string{"RETENTION": "-10m"}, []string{"RETENTION"}},
		{"RETENTION 상한 초과 721h", map[string]string{"RETENTION": "721h"}, []string{"RETENTION"}},
		{"RETENTION 상한 초과 720h1s", map[string]string{"RETENTION": "720h1s"}, []string{"RETENTION"}},
		{"RETENTION 단위 없음", map[string]string{"RETENTION": "24"}, []string{"RETENTION"}},
		{"RETENTION 잘못된 형식", map[string]string{"RETENTION": "invalid"}, []string{"RETENTION"}},
		{
			"복수 오류 동시 보고",
			map[string]string{"GRPC_PORT": "0", "DB_PATH": "", "RETENTION": "10s"},
			[]string{"GRPC_PORT", "DB_PATH", "RETENTION"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadCollector(mapLookup(tt.env))
			if err == nil {
				t.Fatal("오류가 없다")
			}
			for _, name := range tt.want {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("%s 오류가 없다:\n%v", name, err)
				}
			}
		})
	}
}
