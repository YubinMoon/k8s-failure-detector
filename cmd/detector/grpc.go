package main

import (
	"context"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/YubinMoon/k8s-failure-detector/internal/detect"
	detpb "github.com/YubinMoon/k8s-failure-detector/proto/detection"
)

// detectorServer는 Dashboard의 GetState 호출을 받는다.
// 판정 결과를 protobuf 메시지로 바꾸는 일을 여기에 두어 internal/detect가 응답 형식에 묶이지 않게 한다.
type detectorServer struct {
	detpb.UnimplementedDetectorServer
	engine *detect.Engine
}

// GetState는 마지막 판정 결과를 돌려준다.
func (s *detectorServer) GetState(context.Context, *detpb.GetStateRequest) (*detpb.State, error) {
	return toProto(s.engine.State()), nil
}

// 문자열 상태 → proto enum
var (
	serviceStatuses = map[string]detpb.ServiceStatus{
		detect.StatusUp:        detpb.ServiceStatus_SERVICE_STATUS_UP,
		detect.StatusWarn:      detpb.ServiceStatus_SERVICE_STATUS_WARN,
		detect.StatusDown:      detpb.ServiceStatus_SERVICE_STATUS_DOWN,
		detect.StatusSuspected: detpb.ServiceStatus_SERVICE_STATUS_SUSPECTED,
		detect.StatusUnknown:   detpb.ServiceStatus_SERVICE_STATUS_UNKNOWN,
	}
	nodeStatuses = map[string]detpb.NodeStatus{
		detect.StatusUp:          detpb.NodeStatus_NODE_STATUS_UP,
		detect.StatusWarn:        detpb.NodeStatus_NODE_STATUS_WARN,
		detect.StatusUnreachable: detpb.NodeStatus_NODE_STATUS_UNREACHABLE,
		detect.StatusSuspected:   detpb.NodeStatus_NODE_STATUS_SUSPECTED,
	}
	instanceStates = map[string]detpb.InstanceState{
		detect.InstanceHealthy:      detpb.InstanceState_INSTANCE_STATE_HEALTHY,
		detect.InstanceFailing:      detpb.InstanceState_INSTANCE_STATE_FAILING,
		detect.InstancePending:      detpb.InstanceState_INSTANCE_STATE_PENDING,
		detect.InstanceUnobservable: detpb.InstanceState_INSTANCE_STATE_UNOBSERVABLE,
	}
	rules = map[string]detpb.Rule{
		detect.RuleCPUHigh:            detpb.Rule_RULE_CPU_HIGH,
		detect.RuleMemoryHigh:         detpb.Rule_RULE_MEMORY_HIGH,
		detect.RuleServiceUnavailable: detpb.Rule_RULE_SERVICE_UNAVAILABLE,
		detect.RuleLatencyHigh:        detpb.Rule_RULE_LATENCY_HIGH,
		detect.RuleNodeNetwork:        detpb.Rule_RULE_NODE_NETWORK_DEGRADED,
		detect.RuleNodeUnreachable:    detpb.Rule_RULE_NODE_UNREACHABLE,
	}
	severities = map[string]detpb.Severity{
		detect.Warning:  detpb.Severity_SEVERITY_WARNING,
		detect.Critical: detpb.Severity_SEVERITY_CRITICAL,
	}
	incidentStates = map[string]detpb.IncidentState{
		detect.Firing:   detpb.IncidentState_INCIDENT_STATE_FIRING,
		detect.Resolved: detpb.IncidentState_INCIDENT_STATE_RESOLVED,
	}
)

// toProto는 판정 결과를 응답 메시지로 바꾼다. 값이 없는 항목은 0으로 채우지 않고 비운다.
func toProto(st detect.State) *detpb.State {
	out := &detpb.State{
		GeneratedAt: timestamp(st.GeneratedAt),
		Observation: &detpb.Observation{
			Ok: st.Observation.OK, LastSuccessAt: timestamp(st.Observation.LastSuccessAt), Message: st.Observation.Message,
		},
		Thresholds: &detpb.Thresholds{
			NodeCpuPercent: st.Thresholds.NodeCPUPercent, NodeMemoryPercent: st.Thresholds.NodeMemoryPercent,
			PodCpuLimitPercent: st.Thresholds.PodCPULimitPercent, ProbeLatencyMs: st.Thresholds.ProbeLatencyMs,
		},
		Summary: &detpb.Summary{
			Nodes: uint32(st.Summary.Nodes), Services: uint32(st.Summary.Services),
			Up: uint32(st.Summary.Up), Warn: uint32(st.Summary.Warn), Down: uint32(st.Summary.Down),
			Suspected: uint32(st.Summary.Suspected), Unknown: uint32(st.Summary.Unknown),
		},
	}
	for _, s := range st.Services {
		svc := &detpb.Service{Id: s.ID, Name: s.Name, Status: serviceStatuses[s.Status], Reason: s.Reason}
		for _, in := range s.Instances {
			svc.Instances = append(svc.Instances, &detpb.Instance{
				Pod: in.Pod, Node: in.Node, State: instanceStates[in.State], ProbeResult: optString(in.ProbeResult),
			})
		}
		out.Services = append(out.Services, svc)
	}
	for _, n := range st.Nodes {
		out.Nodes = append(out.Nodes, &detpb.Node{
			Name: n.Name, Status: nodeStatuses[n.Status], Reason: n.Reason,
			LastHeartbeatAt: timestamp(n.LastHeartbeatAt), AgentStartedAt: timestamp(n.AgentStartedAt),
		})
	}
	for _, inc := range st.Incidents {
		pi := &detpb.Incident{
			Id: inc.ID, Rule: rules[inc.Rule], Target: inc.Target, Severity: severities[inc.Severity],
			State: incidentStates[inc.State], Title: inc.Title,
			StartedAt: timestamp(inc.StartedAt), DetectedAt: timestamp(inc.DetectedAt),
			LastViolationAt: timestamp(inc.LastViolationAt), RecoveredAt: timestamp(inc.RecoveredAt),
			Affected: inc.Affected, Evidence: evidence(inc.Evidence),
		}
		if inc.RecoveryEvidence != nil {
			pi.RecoveryEvidence = evidence(*inc.RecoveryEvidence)
		}
		for _, c := range inc.Changes {
			pi.Changes = append(pi.Changes, &detpb.IncidentChange{At: timestamp(c.At), Severity: severities[c.Severity], Note: c.Note})
		}
		out.Incidents = append(out.Incidents, pi)
	}
	return out
}

func evidence(ev detect.Evidence) *detpb.Evidence {
	out := &detpb.Evidence{Source: ev.Source, Metric: ev.Metric, Threshold: ev.Threshold, Note: ev.Note}
	if ev.Required > 0 { // 0은 "비움"(시간으로 판정하는 Heartbeat 규칙)
		required := uint32(ev.Required)
		out.Required = &required
	}
	for _, s := range ev.Samples {
		out.Samples = append(out.Samples, &detpb.EvidenceSample{
			ObservedAt: timestamp(s.ObservedAt), Target: s.Target, Value: s.Value, Result: optString(s.Result),
		})
	}
	return out
}

// timestamp는 비어 있는 시각을 nil로 둔다.
func timestamp(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

// optString은 빈 문자열을 nil로 둔다.
func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
