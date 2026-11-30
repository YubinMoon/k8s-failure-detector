// Package cgroup은 cgroup v2 트리에서 Pod·컨테이너 디렉터리를 찾고 사용량 파일을 읽는다.
package cgroup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var ErrNotFound = errors.New("cgroup not found")

const maxDepth = 6

// systemd(kubepods-burstable-pod<UID_>.slice)와 cgroupfs(pod<UID>) 이름을 함께 잡는다.
var podDirRe = regexp.MustCompile(`(?:^|-)pod([0-9a-f_-]{32,36})(?:\.slice)?$`)

// Scan은 root를 깊이 6까지 훑어 Pod cgroup 디렉터리를 찾는다.
// 키는 Kubernetes 표기의 Pod UID, 값은 디렉터리 절대 경로.
func Scan(root string) (map[string]string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	pods := map[string]string{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if path == root {
			return wrap(err)
		}
		if err != nil || !d.IsDir() {
			return nil // 탐색 중 사라졌거나 권한이 없는 하위 항목은 건너뛴다
		}
		if m := podDirRe.FindStringSubmatch(d.Name()); m != nil {
			pods[strings.ReplaceAll(m[1], "_", "-")] = path
			return fs.SkipDir
		}
		if strings.Count(path[len(root):], string(filepath.Separator)) >= maxDepth {
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return pods, nil
}

// ContainerDir은 podDir 바로 아래에서 이름에 containerID가 들어 있는 디렉터리를 돌려준다.
func ContainerDir(podDir, containerID string) (string, error) {
	if containerID == "" {
		return "", ErrNotFound
	}
	dirs, err := subdirs(podDir)
	if err != nil {
		return "", err
	}
	for _, dir := range dirs {
		if strings.Contains(filepath.Base(dir), containerID) {
			return dir, nil
		}
	}
	return "", fmt.Errorf("%w: container %s in %s", ErrNotFound, containerID, podDir)
}

// CPUUsageUsec은 cpu.stat의 usage_usec(누적 CPU 시간, µs)을 읽는다.
func CPUUsageUsec(containerDir string) (uint64, error) {
	path := filepath.Join(containerDir, "cpu.stat")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, wrap(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "usage_usec" {
			return strconv.ParseUint(f[1], 10, 64)
		}
	}
	return 0, fmt.Errorf("%s: usage_usec not found", path)
}

// MemoryCurrent는 memory.current(bytes)를 읽는다.
func MemoryCurrent(containerDir string) (uint64, error) {
	data, err := os.ReadFile(filepath.Join(containerDir, "memory.current"))
	if err != nil {
		return 0, wrap(err)
	}
	return strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
}

// PodPID는 podDir 바로 아래 cgroup들(이름순)의 cgroup.procs에서 0보다 큰 PID 하나를 돌려준다.
// Pod 디렉터리 자체의 cgroup.procs는 비어 있어 읽지 않는다.
// pause(sandbox) 프로세스가 나올 수 있다. Pod 네트워크 통계(/proc/<PID>/net/dev)는 그래도 읽히므로 그대로 쓴다.
func PodPID(podDir string) (int, error) {
	dirs, err := subdirs(podDir)
	if err != nil {
		return 0, err
	}
	for _, dir := range dirs {
		if pid, err := firstPID(dir); err == nil {
			return pid, nil
		}
		// 그 사이 끝난 컨테이너이거나 PID가 없다. 다른 컨테이너에서 찾는다
	}
	return 0, fmt.Errorf("%w: no pid under %s", ErrNotFound, podDir)
}

// ContainerPID는 containerIDs(Kubernetes가 알려 준 컨테이너 ID) 순서대로 podDir 아래 그 컨테이너의 cgroup을 찾아,
// 0보다 큰 PID 하나를 돌려준다. ID가 비었거나 cgroup·PID가 없는 컨테이너는 건너뛴다.
//
// PodPID와 달리 pause(sandbox) 프로세스를 고르지 않는다. containerd 노드에서 pause는 AppArmor 프로필 없이(unconfined)
// 돌고, cri-containerd.apparmor.d 프로필로 도는 Agent는 같은 프로필 프로세스의 /proc/<PID>/ns/net만 열 수 있다.
// 같은 Pod의 컨테이너는 네트워크 namespace를 같이 쓰므로 어느 앱 컨테이너 PID든 결과가 같다.
func ContainerPID(podDir string, containerIDs []string) (int, error) {
	for _, id := range containerIDs {
		dir, err := ContainerDir(podDir, id)
		if err != nil {
			continue // 시작 전이거나 끝난 컨테이너
		}
		if pid, err := firstPID(dir); err == nil {
			return pid, nil
		}
	}
	return 0, fmt.Errorf("%w: no container pid under %s", ErrNotFound, podDir)
}

// firstPID는 dir의 cgroup.procs에서 0보다 큰 첫 PID를 돌려준다.
func firstPID(dir string) (int, error) {
	data, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return 0, wrap(err)
	}
	for _, f := range strings.Fields(string(data)) {
		// 0은 다른 PID namespace의 프로세스라 /proc에서 찾을 수 없다
		if pid, err := strconv.Atoi(f); err == nil && pid > 0 {
			return pid, nil
		}
	}
	return 0, fmt.Errorf("%w: no pid in %s", ErrNotFound, dir)
}

// subdirs는 dir 바로 아래 디렉터리 경로를 이름 순으로 돌려준다.
func subdirs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, wrap(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, filepath.Join(dir, e.Name()))
		}
	}
	return dirs, nil
}

func wrap(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return err
}
