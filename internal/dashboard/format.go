package dashboard

import (
	"fmt"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// 이름과 값 표기: 상태 이름, 상태 색, 단위가 붙은 값, 시각과 시간 길이.

// serviceStatus, nodeStatus는 enum을 화면에 적는 이름(UP, WARN 등)으로 바꾼다.
func serviceStatus(s detpb.ServiceStatus) string {
	return strings.TrimPrefix(s.String(), "SERVICE_STATUS_")
}

func nodeStatus(s detpb.NodeStatus) string {
	return strings.TrimPrefix(s.String(), "NODE_STATUS_")
}

// severityName은 심각도를 소문자 이름(warning, critical)으로 바꾼다. 그래프·타임라인의 CSS 클래스로 쓴다.
func severityName(s detpb.Severity) string {
	return strings.ToLower(strings.TrimPrefix(s.String(), "SEVERITY_"))
}

// severityIcon은 장애 심각도의 아이콘 모양이다. critical은 DOWN(사각형), warning은 WARN(삼각형)과 같다.
func severityIcon(s detpb.Severity) string {
	switch s {
	case detpb.Severity_SEVERITY_CRITICAL:
		return "DOWN"
	case detpb.Severity_SEVERITY_WARNING:
		return "WARN"
	}
	return "UNKNOWN"
}

// classOf는 상태·심각도 이름을 상태 색(CSS 클래스)으로 바꾼다. 칸, 요약, 장애 목록에서 같은 색을 쓴다.
func classOf(name string) string {
	switch strings.ToUpper(name) {
	case "UP":
		return "up"
	case "WARN", "WARNING":
		return "warn"
	case "DOWN", "UNREACHABLE", "CRITICAL":
		return "down"
	case "SUSPECTED":
		return "suspected"
	default:
		return "unknown"
	}
}

// ms, pct, mibText는 값을 단위와 함께 적는다. 작은 값만 소수 한 자리를 둔다.
func ms(v float64) string {
	if v < 100 {
		return fmt.Sprintf("%.1f ms", v)
	}
	return fmt.Sprintf("%.0f ms", v)
}

func pct(v float64) string {
	if v < 10 {
		return fmt.Sprintf("%.1f%%", v)
	}
	return fmt.Sprintf("%.0f%%", v)
}

func mibText(v float64) string {
	if v < 100 {
		return fmt.Sprintf("%.1f MiB", v)
	}
	return fmt.Sprintf("%.0f MiB", v)
}

// rate는 초당 바이트를 적는다. 값이 없으면 "-"다.
func rate(v *float64) string {
	switch {
	case v == nil:
		return "-"
	case *v >= 1e6:
		return fmt.Sprintf("%.1f MB/s", *v/1e6)
	case *v >= 1e3:
		return fmt.Sprintf("%.0f KB/s", *v/1e3)
	}
	return fmt.Sprintf("%.0f B/s", *v)
}

// clock은 시각을 UTC로 적는다. 다른 구성 요소의 로그와 같은 기준으로 비교하기 위해서다. 시각이 없으면 ""다.
func clock(t *timestamppb.Timestamp) string {
	if t == nil {
		return ""
	}
	return hms(t) + " UTC"
}

// hms는 시각을 "15:04:05"(UTC)로 적는다. 장애 카드처럼 좁은 곳에 쓰고, 판정 줄에 UTC를 밝혀 둔다.
func hms(t *timestamppb.Timestamp) string {
	if t == nil {
		return ""
	}
	return t.AsTime().UTC().Format("15:04:05")
}

// ago는 t부터 now까지 지난 시간이다.
func ago(now, t time.Time) string {
	sec := int(max(now.Sub(t), 0).Seconds())
	switch {
	case sec < 120:
		return fmt.Sprintf("%d초 전", sec)
	case sec < 2*3600:
		return fmt.Sprintf("%d분 전", sec/60)
	default:
		return fmt.Sprintf("%d시간 전", sec/3600)
	}
}

// dur은 시간 길이를 짧게 적는다(40초, 2분 5초, 1시간 3분). 음수는 0초다.
func dur(d time.Duration) string {
	sec := int(max(d, 0).Seconds())
	switch {
	case sec < 60:
		return fmt.Sprintf("%d초", sec)
	case sec < 3600:
		if sec%60 == 0 {
			return fmt.Sprintf("%d분", sec/60)
		}
		return fmt.Sprintf("%d분 %d초", sec/60, sec%60)
	default:
		return fmt.Sprintf("%d시간 %d분", sec/3600, sec%3600/60)
	}
}
