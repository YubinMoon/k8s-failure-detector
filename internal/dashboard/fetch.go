package dashboard

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// chunkSize는 Collector를 한 번에 조회하는 기간이다.
// Query는 기간 안의 8개 표를 모두 돌려주므로, 긴 기간을 한 번에 받으면 gRPC 기본 응답 한도(4MiB)를 넘을 수 있다.
// 나눠 조회하면 조회 사이에 Collector가 보고를 저장할 수도 있다(DB 연결이 하나라 조회 중에는 저장이 기다린다).
const chunkSize = time.Minute

// fetchMetrics는 [from, to)를 1분씩 나눠 차례로 조회하고 결과를 이어 붙인다.
// 조회 기간은 from을 포함하고 to를 제외하므로 이어 붙인 조각 사이에 행이 겹치거나 빠지지 않는다.
// 제한 시간은 조각 전체에 한 번 적용한다. 조각 하나라도 실패하면 전체를 실패로 돌려준다.
// 일부 구간만 그리면 빈 구간이 장애처럼 보일 수 있기 때문이다.
func fetchMetrics(ctx context.Context, c detpb.CollectorClient, from, to time.Time, timeout time.Duration) (*detpb.QueryResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out := &detpb.QueryResponse{}
	for start := from; start.Before(to); start = start.Add(chunkSize) {
		end := start.Add(chunkSize)
		if end.After(to) {
			end = to
		}
		resp, err := c.Query(ctx, &detpb.QueryRequest{From: timestamppb.New(start), To: timestamppb.New(end)})
		if err != nil {
			return nil, fmt.Errorf("query collector %s~%s: %w", start.Format(time.TimeOnly), end.Format(time.TimeOnly), err)
		}
		proto.Merge(out, resp) // repeated 필드(표마다의 행 목록)는 뒤에 이어 붙는다
	}
	return out, nil
}

// fetchState는 Detection Engine의 마지막 판정 결과를 가져온다.
func fetchState(ctx context.Context, d detpb.DetectorClient, timeout time.Duration) (*detpb.State, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	st, err := d.GetState(ctx, &detpb.GetStateRequest{})
	if err != nil {
		return nil, fmt.Errorf("get state: %w", err)
	}
	return st, nil
}

// fetchConnections는 서비스 토폴로지용 연결 보고·연결·missing 행을 [from, to) 범위 전체로 한 번에 가져온다.
// 기존 화면처럼 1분씩 나누지 않는다. 연결 행만 받으므로 응답이 작다고 보고, 15분 범위의 응답 시간과 크기는 클러스터에서 잰다.
func fetchConnections(ctx context.Context, c detpb.TopologyClient, from, to time.Time, timeout time.Duration) (*detpb.QueryConnectionsResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := c.QueryConnections(ctx, &detpb.QueryRequest{From: timestamppb.New(from), To: timestamppb.New(to)})
	if err != nil {
		return nil, fmt.Errorf("query connections: %w", err)
	}
	return resp, nil
}
