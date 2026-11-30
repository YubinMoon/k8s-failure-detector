package cgroup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const (
	cidA = "c5690a3d1f0e4b7a9c2d8e6f1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d"
	cidB = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0"

	kindPod       = "kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-burstable.slice/kubelet-kubepods-burstable-pod4dba4f82_c766_4c96_944e_85d99b5166f3.slice"
	staticPod     = "kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-burstable.slice/kubelet-kubepods-burstable-pode8cd0e01cbf196a61db3d3f1bcbd5c04.slice"
	burstablePod  = "kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod11111111_2222_3333_4444_555555555555.slice"
	bestEffortPod = "kubepods.slice/kubepods-besteffort.slice/kubepods-besteffort-pod22222222_3333_4444_5555_666666666666.slice"
	guaranteedPod = "kubepods.slice/kubepods-pod33333333_4444_5555_6666_777777777777.slice"
	cgroupfsPod   = "kubepods/burstable/pod44444444-5555-6666-7777-888888888888"
	depth6Pod     = "a/b/c/d/e/pod55555555-6666-7777-8888-999999999999"
	depth7Pod     = "a/b/c/d/e/f/pod66666666-7777-8888-9999-aaaaaaaaaaaa"
)

// write는 root 아래에 파일을 만든다(중간 디렉터리 포함).
func write(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{
		kindPod + "/cri-containerd-" + cidA + ".scope",
		kindPod + "/cri-containerd-" + cidB + ".scope",
		staticPod,
		burstablePod + "/cri-containerd-" + cidA + ".scope",
		bestEffortPod,
		guaranteedPod + "/crio-" + cidA + ".scope",
		cgroupfsPod + "/" + cidA,
		depth6Pod,
		depth7Pod,
	} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// 디렉터리가 아닌 항목은 Pod 이름 규칙에 맞아도 무시한다.
	write(t, root, "kubepods/pod77777777-8888-9999-aaaa-bbbbbbbbbbbb", "")
	return root
}

func TestScan(t *testing.T) {
	root := tree(t)
	got, err := Scan(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"4dba4f82-c766-4c96-944e-85d99b5166f3": kindPod,
		"e8cd0e01cbf196a61db3d3f1bcbd5c04":     staticPod,
		"11111111-2222-3333-4444-555555555555": burstablePod,
		"22222222-3333-4444-5555-666666666666": bestEffortPod,
		"33333333-4444-5555-6666-777777777777": guaranteedPod,
		"44444444-5555-6666-7777-888888888888": cgroupfsPod,
		"55555555-6666-7777-8888-999999999999": depth6Pod,
	}
	// QoS 디렉터리, 깊이 7의 Pod, 파일은 want에 없으므로 개수 비교로 함께 확인된다.
	if len(got) != len(want) {
		t.Errorf("Scan = %d개 %v, want %d개", len(got), got, len(want))
	}
	for uid, rel := range want {
		if got[uid] != filepath.Join(root, rel) {
			t.Errorf("Scan[%s] = %q, want %q", uid, got[uid], filepath.Join(root, rel))
		}
	}
}

func TestScanRootMissing(t *testing.T) {
	if _, err := Scan(filepath.Join(t.TempDir(), "none")); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestContainerDir(t *testing.T) {
	root := tree(t)
	tests := []struct {
		name, podDir, id, want string // want가 ""이면 ErrNotFound
	}{
		{"kind", kindPod, cidA, "cri-containerd-" + cidA + ".scope"},
		{"kind 두 번째 컨테이너", kindPod, cidB, "cri-containerd-" + cidB + ".scope"},
		{"crio", guaranteedPod, cidA, "crio-" + cidA + ".scope"},
		{"cgroupfs", cgroupfsPod, cidA, cidA},
		{"없는 ID", kindPod, "deadbeef", ""},
		{"빈 ID", kindPod, "", ""},
		{"컨테이너 없는 Pod", staticPod, cidA, ""},
		{"없는 Pod 디렉터리", "none", cidA, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podDir := filepath.Join(root, tt.podDir)
			got, err := ContainerDir(podDir, tt.id)
			if tt.want == "" {
				if !errors.Is(err, ErrNotFound) {
					t.Errorf("got %q, err = %v, want ErrNotFound", got, err)
				}
				return
			}
			if err != nil || got != filepath.Join(podDir, tt.want) {
				t.Errorf("got %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestCPUUsageUsec(t *testing.T) {
	tests := []struct {
		name     string
		content  *string // nil이면 파일 없음
		want     uint64
		wantErr  bool
		notFound bool
	}{
		{"첫 줄", new("usage_usec 123456\nuser_usec 100000\nsystem_usec 23456\n"), 123456, false, false},
		{"셋째 줄", new("user_usec 100000\nsystem_usec 23456\nusage_usec 987\nnr_periods 0\n"), 987, false, false},
		{"값 0", new("usage_usec 0\n"), 0, false, false},
		{"줄 없음", new("user_usec 100000\nsystem_usec 23456\n"), 0, true, false},
		{"숫자 아님", new("usage_usec abc\n"), 0, true, false},
		{"빈 파일", new(""), 0, true, false},
		{"파일 없음", nil, 0, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.content != nil {
				write(t, dir, "cpu.stat", *tt.content)
			}
			got, err := CPUUsageUsec(dir)
			if got != tt.want || (err != nil) != tt.wantErr || errors.Is(err, ErrNotFound) != tt.notFound {
				t.Errorf("got %d, %v", got, err)
			}
		})
	}
}

func TestMemoryCurrent(t *testing.T) {
	tests := []struct {
		name     string
		content  *string
		want     uint64
		wantErr  bool
		notFound bool
	}{
		{"값", new("11862016\n"), 11862016, false, false},
		{"0", new("0\n"), 0, false, false},
		{"빈 파일", new(""), 0, true, false},
		{"숫자 아님", new("max\n"), 0, true, false},
		{"파일 없음", nil, 0, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.content != nil {
				write(t, dir, "memory.current", *tt.content)
			}
			got, err := MemoryCurrent(dir)
			if got != tt.want || (err != nil) != tt.wantErr || errors.Is(err, ErrNotFound) != tt.notFound {
				t.Errorf("got %d, %v", got, err)
			}
		})
	}
}

func TestPodPID(t *testing.T) {
	tests := []struct {
		name  string
		procs map[string]string // scope 이름 → cgroup.procs 내용
		want  int               // 0이면 ErrNotFound
	}{
		{"한 scope에 PID 둘", map[string]string{"a.scope": "941\n1353\n"}, 941},
		{"이름 순 첫 scope가 0뿐", map[string]string{"a.scope": "0\n", "b.scope": "77\n"}, 77},
		{"0 다음의 양수", map[string]string{"a.scope": "0\n0\n52\n"}, 52},
		{"모두 0", map[string]string{"a.scope": "0\n", "b.scope": "0\n0\n"}, 0},
		{"모두 비어 있음", map[string]string{"a.scope": "", "b.scope": ""}, 0},
		{"scope 없음", nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podDir := t.TempDir()
			// Pod 디렉터리 자체의 cgroup.procs는 읽지 않아야 한다.
			write(t, podDir, "cgroup.procs", "1\n")
			for scope, content := range tt.procs {
				write(t, podDir, scope+"/cgroup.procs", content)
			}
			got, err := PodPID(podDir)
			if got != tt.want || errors.Is(err, ErrNotFound) != (tt.want == 0) {
				t.Errorf("got %d, %v, want %d", got, err, tt.want)
			}
		})
	}
	if _, err := PodPID(filepath.Join(t.TempDir(), "none")); !errors.Is(err, ErrNotFound) {
		t.Errorf("없는 Pod 디렉터리: err = %v, want ErrNotFound", err)
	}
}

// ContainerPID는 pause(sandbox) scope가 아니라 Kubernetes가 알려 준 컨테이너 ID의 scope에서 PID를 찾는다.
func TestContainerPID(t *testing.T) {
	const (
		pause   = "cri-containerd-0a0b0c.scope" // 이름순으로 앱 컨테이너보다 앞에 온다
		app     = "cri-containerd-" + cidA + ".scope"
		sidecar = "cri-containerd-" + cidB + ".scope"
	)
	tests := []struct {
		name  string
		procs map[string]string // scope 이름 → cgroup.procs 내용
		ids   []string
		want  int // 0이면 ErrNotFound
	}{
		{"pause가 이름순 앞이어도 앱 컨테이너 PID", map[string]string{pause: "10\n", app: "20\n"}, []string{cidA}, 20},
		{"앞 컨테이너 cgroup이 없으면 다음 컨테이너", map[string]string{pause: "10\n", sidecar: "30\n"}, []string{cidA, cidB}, 30},
		{"앞 컨테이너에 PID가 없으면 다음 컨테이너", map[string]string{pause: "10\n", app: "0\n", sidecar: "30\n"}, []string{cidA, cidB}, 30},
		{"ID가 빈 컨테이너(시작 전)는 건너뜀", map[string]string{pause: "10\n", app: "20\n"}, []string{"", cidA}, 20},
		{"앱 컨테이너에 PID가 없어도 pause를 쓰지 않음", map[string]string{pause: "10\n", app: ""}, []string{cidA}, 0},
		{"컨테이너 ID 없음", map[string]string{pause: "10\n"}, nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podDir := t.TempDir()
			for scope, content := range tt.procs {
				write(t, podDir, scope+"/cgroup.procs", content)
			}
			got, err := ContainerPID(podDir, tt.ids)
			if got != tt.want || errors.Is(err, ErrNotFound) != (tt.want == 0) {
				t.Errorf("got %d, %v, want %d", got, err, tt.want)
			}
		})
	}
	if _, err := ContainerPID(filepath.Join(t.TempDir(), "none"), []string{cidA}); !errors.Is(err, ErrNotFound) {
		t.Errorf("없는 Pod 디렉터리: err = %v, want ErrNotFound", err)
	}
}
