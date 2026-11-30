# 학교 클라우드 테스트 계획

> 상태: **실행**. 학교 클라우드 클러스터에서 배포 확인, 정상 상태 측정, 관측 쪽 장애 테스트, 장애 실험(축출 확인 제외)을 했습니다. 장애 실험 때는 worker 한 대가 클러스터에 가입하지 못해 노드 3대였습니다. 지금의 Terraform 설정과 레지스트리 이미지로는 노드 4대에 배포해 모두 UP인 것을 확인했습니다.

[kind 테스트](kind-test.md)를 통과한 뒤 교내 DKU Cloud(Apache CloudStack)에 CloudStack Kubernetes Service(CKS)로 4노드 클러스터를 만들어 장애 실험을 하는 계획입니다. kind와 같은 절차는 kind 문서의 해당 절을 가리키고, 학교 클라우드에서 달라지는 것만 자세히 적습니다.

## 목차

1. [목적과 범위](#1-목적과-범위)
2. [진행 순서](#2-진행-순서)
3. [사전 조건](#3-사전-조건)
4. [Terraform 구성](#4-terraform-구성)
5. [클러스터 접속](#5-클러스터-접속)
6. [이미지 배포](#6-이미지-배포)
7. [kind와 달라지는 설정](#7-kind와-달라지는-설정)
8. [배포 확인과 정상 상태 측정](#8-배포-확인과-정상-상태-측정)
9. [장애 실험](#9-장애-실험)
10. [기록 방법](#10-기록-방법)
11. [정리](#11-정리)
12. [문제가 생겼을 때](#12-문제가-생겼을-때)
13. [진행 전 정할 것](#13-진행-전-정할-것)

## 1. 목적과 범위

**kind 테스트에서 넘어오는 것**

이 계획은 kind 테스트의 통과 기준(3절)을 모두 만족한 상태에서 시작합니다. 아래는 여기서 다시 확인만 하고 깊게 다루지 않습니다.

- **배포 파일**: Dockerfile과 `deploy/k8s/` 매니페스트만으로 네 구성 요소가 뜹니다.
- **수집·판정·화면 흐름**: Agent 수집 데이터가 Collector에 쌓이고, Detection Engine이 판정하고, Dashboard 한 화면에 보입니다.
- **관측 실패 구분**: Collector, Detection Engine, Agent가 멈췄을 때 대상 서비스 장애로 표시하지 않습니다.
- **장애 실험 절차**: 노드 장애를 뺀 네 실험의 주입·해제 명령과 시각 기록 방법이 통합니다.

**여기서 새로 확인하는 것**

- **실제 노드 값**: VM마다 따로 잰 노드 CPU·메모리 사용률입니다. kind에서는 호스트 전체 값이라 기록만 합니다.
- **노드 사이 RTT**: VM 사이 TCP 연결 시간의 분포를 보고, 기준값 `NODE_RTT_HIGH_MS`(기본 50)가 정상 값과 노드 지연 실험의 주입 값(80ms) 사이에 있는지 확인합니다.
- **실제 노드 장애**: VM을 정지했을 때의 Heartbeat 두절, UNREACHABLE 판정, 영향 서비스 표시, 그리고 Kubernetes의 NotReady·Pod 축출과의 시간 관계를 봅니다.
- **Kubernetes 1.32와 CKS 노드 구성**: kind(1.37)에서 만든 매니페스트가 CKS가 만든 노드(cgroup, Calico 인터페이스, 저장소 클래스, taint, 노드 도구)에서 그대로 동작하는지 확인합니다.
- **실험 결과 수치**: 다섯 장애 실험의 탐지·복구 지연과 오탐·미탐입니다. 결과로는 이 환경에서 잰 값을 씁니다.

**범위 밖**

- **클러스터 확장·업그레이드**: 노드 4개가 계정의 CPU·메모리 한도를 모두 쓰므로 노드를 늘리거나 바꾸는 실험은 하지 않습니다.
- **외부 공개**: Dashboard는 kind와 같이 `kubectl port-forward`로만 엽니다. NodePort나 별도 public IP를 만들지 않습니다.

## 2. 진행 순서

각 단계의 통과 기준을 모두 만족해야 다음 단계로 넘어갑니다.

1. **사전 조건 확인**: kind 테스트 통과, VPN 연결, 할당량을 확인합니다.
2. **클러스터 만들기**: Terraform `plan`을 먼저 확인한 뒤 CKS 클러스터를 만듭니다.
3. **접속과 노드 점검**: kubeconfig를 받고, 노드에 SSH로 들어가 kind와 달라지는 항목을 확인합니다.
4. **배포**: Online Boutique와 모니터링 매니페스트를 올립니다. 네 구성 요소 이미지는 노드가 레지스트리에서 받습니다.
5. **배포 확인과 정상 상태 측정**: kind 7절을 다시 확인하고 장애 없이 60분 둡니다.
6. **관측 쪽 장애 테스트**: kind 9절을 한 번씩 다시 합니다.
7. **장애 실험**: 다섯 실험을 회차마다 기록하며 반복합니다.
8. **정리**: 클러스터를 지우고 할당량이 돌아왔는지 확인합니다.

## 3. 사전 조건

**kind 테스트 통과 기준**

- **배포 확인**: kind 문서 [7절](kind-test.md#7-배포-확인)의 통과 기준을 모두 만족합니다.
- **정상 상태**: kind 문서 [8절](kind-test.md#8-정상-상태-측정)의 30분 측정에서 오탐이 없습니다. 오탐이 있었다면 원인을 기록하고 설정을 조정한 뒤 다시 측정해 없어야 합니다.
- **관측 쪽 장애**: kind 문서 [9절](kind-test.md#9-관측-쪽-장애-테스트)의 기대 결과를 만족합니다.
- **장애 실험 연습**: kind 문서 [10절](kind-test.md#10-장애-실험-예행-연습)에서 노드 장애를 뺀 네 실험을 한 번씩 해 주입·해제 명령과 기록 방법이 통합니다.
- **코드 상태**: kind 테스트에서 고친 코드와 배포 파일이 커밋되어 있고 Go 검사 4종을 통과합니다.

**확인된 환경 (2026-11-28 조회)**

- **CloudStack**: 4.19.2.0, zone `DKU`(Advanced, KVM), API `https://dku.kloud.zone/client/api`. CKS가 켜져 있고(`kubernetesserviceenabled: true`), CKS 실험 기능은 꺼져 있습니다(`kubernetesclusterexperimentalfeaturesenabled: false`).
- **CKS 버전**: `Kubernetes_1.32.5_with_Calico`, `Kubernetes_1.29.7_with_Calico`. 노드 최소 사양은 2코어·2048MiB입니다.
- **서비스 오퍼링**: `Medium` 2코어/4096MiB, root disk 20GB입니다. HA가 꺼져 있어(`offerha: false`) 멈춘 VM을 CloudStack이 자동으로 다시 켜지 않습니다.
- **네트워크 오퍼링**: `DefaultNetworkOfferingforKubernetesService`(Isolated)입니다. SourceNat, Firewall, PortForwarding, Lb 등을 제공하고, 밖으로 나가는 연결을 기본으로 허용합니다(`egressdefaultpolicy: true`).
- **Public IP**: 할당할 수 있는 public IP가 `10.0.1.x`처럼 10.0.0.0/16 안에 있습니다. 그래서 CKS가 받을 IP도 지금의 VPN 분할 터널(10.0.0.0/16) 경로로 닿을 것으로 예상합니다. 실제 IP는 생성 뒤 5절에서 확인합니다.
- **계정 한도**: VM 8, CPU 8, 메모리 16384MiB, primary storage 120GB, volume 8, network 4, public IP 8

**도구**

- **Terraform 1.17.2**: `~/.local/bin/terraform`
- **Docker, grpcurl, jq, ssh, curl**: kind 테스트와 같습니다.
- **kubectl 1.32**: 설치된 kubectl v1.37.2는 서버 1.32와 지원 범위(±1 minor) 밖이므로 5절에서 1.32.5를 따로 받습니다.

**VPN 연결**

```sh
docker ps --filter name=dku-vpn --format '{{.Names}} {{.Status}}'
ip route get 10.0.0.1
ping -c 3 10.0.0.1
```

- **통과 기준**: `dku-vpn`이 Up이고, 10.0.0.1로 가는 경로가 `tun0`이며 핑이 성공합니다.
- **VPN 관리**: VPN 컨테이너를 켜고 끄는 일은 이 계획에서 다루지 않습니다.

**할당량**

이 계획이 쓰는 양입니다.

- **VM·CPU·메모리**: Medium 4대로 VM 4, CPU 8, 메모리 16384MiB입니다. CPU와 메모리 한도를 꽉 채웁니다. CKS가 만드는 가상 라우터는 시스템 VM이라 계정 한도에 들어가지 않는 것으로 봅니다(확인 필요).
- **저장소**: root disk 20GB × 4 = 80GB, volume 4개입니다.
- **네트워크·IP**: Terraform이 만드는 isolated network 1개와 CKS가 받는 source NAT public IP 1개입니다. `frontend-external`이 IP를 받으면 1개를 더 씁니다(7절).
- **생성 전 확인**: CloudStack 웹 UI 대시보드에서 계정의 VM이 0개이고 CPU·메모리 사용량이 0인지 봅니다. 기본 설정에서는 정지된 VM도 CPU·메모리 사용량에 들어가므로, VM이 하나라도 남아 있으면 생성이 실패합니다. `terraform plan`은 할당량을 검사하지 않습니다.

**인증 정보**

provider는 `CLOUDSTACK_API_URL`, `CLOUDSTACK_API_KEY`, `CLOUDSTACK_SECRET_KEY` 환경 변수를 읽습니다. 키는 셸 설정에 있으므로 값은 출력하지 않고 설정 여부만 봅니다.

```sh
export CLOUDSTACK_API_URL=https://dku.kloud.zone/client/api
test -n "$CLOUDSTACK_API_KEY" && test -n "$CLOUDSTACK_SECRET_KEY" && echo "keys set"
```

**SSH 키**

노드에 들어가 네트워크 지연·노드 장애 실험을 하거나 직접 빌드한 이미지를 넣으려면 SSH가 필요합니다. 이 실험 전용 키를 만들고 공개키만 Terraform으로 CloudStack에 등록합니다.

```sh
ssh-keygen -t ed25519 -f ~/.ssh/dku-cks -C dku-cks
```

개인키 `~/.ssh/dku-cks`는 이 PC에만 두고 저장소나 기록 폴더에 복사하지 않습니다.

**기록 폴더**

명령 출력과 화면 캡처는 저장소 밖 폴더에 모읍니다.

```sh
OUT=~/cloud-test/$(date -u +%Y%m%d)
mkdir -p "$OUT"
```

## 4. Terraform 구성

**파일 (`deploy/cloudstack/`)**

- **`main.tf`**: Terraform·provider 버전 고정, provider 설정, SSH 키 쌍, 노드 네트워크, CKS 클러스터, kubeconfig data source
- **`variables.tf`**: 아래 변수와 기본값입니다. 기본값으로 충분하므로 `terraform.tfvars`는 두지 않습니다.
- **`outputs.tf`**: API 서버 IP와 kubeconfig(sensitive)
- **`.gitignore`**: state, plan 파일, 변수 파일을 git에서 뺍니다.
- **`.terraform.lock.hcl`**: `terraform init`이 만드는 provider 잠금 파일입니다. 같은 provider를 다시 받을 수 있게 커밋합니다.
- **`collector-pv.yaml`**: 저장소 클래스가 없을 때 Collector가 쓸 `local` PersistentVolume입니다(7절). Terraform 파일이 아니라 `kubectl`로 적용합니다.

**`main.tf`의 내용**

```hcl
terraform {
  required_version = "~> 1.17"
  required_providers {
    cloudstack = {
      source  = "cloudstack/cloudstack"
      version = "0.7.0"
    }
  }
}

# API 주소와 키는 CLOUDSTACK_API_URL, CLOUDSTACK_API_KEY, CLOUDSTACK_SECRET_KEY 환경 변수에서 읽는다.
provider "cloudstack" {
  # 비동기 작업 하나를 기다리는 시간(초). 기본 300초는 노드 4개를 만드는 CKS 생성에 짧을 수 있다.
  timeout = 1800
}

# 공개키만 등록한다. 개인키는 CloudStack과 state에 들어가지 않는다.
resource "cloudstack_ssh_keypair" "cks" {
  name       = var.keypair_name
  public_key = file(pathexpand(var.ssh_public_key_path))
}

# 노드가 쓸 Isolated 네트워크를 클러스터보다 먼저 만든다.
# 이유: 이 zone의 게스트 네트워크는 1450바이트보다 큰 패킷을 버린다(MTU 1450).
#   - CKS가 네트워크를 직접 만들면 MTU가 1500으로 잡혀, 노드가 큰 패킷을 보내다 kubelet·Calico 연결이 멈췄다.
#   - createNetwork API로 만든 네트워크는 zone 상한인 1450을 MTU로 갖고,
#     가상 라우터 DHCP가 노드에 MTU 1450을 알려 주므로 노드에서 따로 MTU를 고칠 필요가 없다.
# 공인 IP, 방화벽·포트포워딩 규칙은 이 네트워크 위에 CKS가 만든다.
resource "cloudstack_network" "k8s" {
  name             = "${var.cluster_name}-network"
  display_text     = "${var.cluster_name} Kubernetes nodes"
  cidr             = var.network_cidr
  network_offering = var.network_offering # CKS용 offering이라 CKS가 요구하는 서비스(UserData·방화벽·포트포워딩 등)가 있다
  zone             = var.zone
}

resource "cloudstack_kubernetes_cluster" "this" {
  name               = var.cluster_name
  zone               = var.zone
  kubernetes_version = var.kubernetes_version
  service_offering   = var.service_offering
  size               = var.worker_count      # worker 수. control-plane은 기본 1개
  noderootdisksize   = var.node_root_disk_gb # provider 기본값이 8GB라 명시한다
  keypair            = cloudstack_ssh_keypair.cks.name
  network_id         = cloudstack_network.k8s.id # 위에서 만든 MTU 1450 네트워크를 쓴다
}

# 클러스터가 Running이 된 뒤 kubeconfig를 읽는다. 값은 state에 평문으로 저장된다.
data "cloudstack_kubernetes_cluster_config" "this" {
  cluster_id = cloudstack_kubernetes_cluster.this.id
}
```

**`variables.tf`의 변수**

- **`cluster_name`**: `failure-detector`. 노드(VM) 이름의 앞부분이 됩니다.
- **`zone`**: `DKU`
- **`network_offering`**: `DefaultNetworkOfferingforKubernetesService`. 노드 네트워크의 오퍼링 이름입니다.
- **`network_cidr`**: `192.168.0.0/24`. 노드 네트워크의 주소 범위입니다.
- **`kubernetes_version`**: `Kubernetes_1.32.5_with_Calico`(CloudStack에 등록된 이름)
- **`service_offering`**: `Medium`
- **`worker_count`**: 3
- **`node_root_disk_gb`**: 20. 오퍼링의 root disk와 같은 값입니다.
- **`keypair_name`**: `failure-detector-cks`
- **`ssh_public_key_path`**: `~/.ssh/dku-cks.pub`

**`outputs.tf`의 내용**

```hcl
output "api_ip" {
  value = cloudstack_kubernetes_cluster.this.ip_address
}

output "kubeconfig" {
  value     = data.cloudstack_kubernetes_cluster_config.this.config_data
  sensitive = true # plan·apply 출력에 내용을 보이지 않는다
}
```

**`.gitignore`의 내용**

```gitignore
.terraform/
*.tfstate
*.tfstate.*
*.tfplan
*.tfvars
crash.log
```

**provider 0.7.0의 CKS 인자**

아래는 provider 문서와 0.7.0 소스, CloudStack 4.19 CKS 문서를 기준으로 한 내용입니다.

- **필수**: `name`, `zone`, `kubernetes_version`, `service_offering`입니다. 이름을 ID로 바꾸는 일은 apply 때 하므로 이름이 틀려도 `plan`에서는 드러나지 않습니다. 위 값은 3절에서 조회한 이름입니다.
- **`size`**: worker 노드 수입니다(기본 1). control-plane 수(`control_nodes_size`)는 기본 1을 씁니다.
- **`noderootdisksize`**: provider 문서에는 기본 20으로 적혀 있지만 0.7.0 소스의 기본값은 8입니다. Online Boutique 이미지와 로그를 담기에 8GB는 작으므로 20을 적습니다.
- **`keypair`**: 없으면 사용자 키가 노드에 들어가지 않아 SSH로 접속할 수 없습니다. 바꾸면 클러스터를 다시 만들어야 합니다.
- **`network_id`**: 먼저 만든 `cloudstack_network.k8s`를 넘깁니다. 이 zone의 게스트 네트워크는 1450바이트보다 큰 패킷을 버립니다. CKS가 네트워크를 만들게 하던 예전 방식에서는 MTU가 1500으로 잡혀 kubelet·Calico 연결이 멈췄습니다. 먼저 만든 네트워크는 MTU가 1450이고 DHCP로 노드에 전달되므로 노드에서 따로 고치지 않습니다. public IP와 API 서버(6443)·노드 SSH(2222부터 노드 수만큼) 규칙은 CKS가 이 네트워크 위에 만들므로 해당 리소스를 따로 만들지 않습니다.
- **쓰지 않는 인자**: `etcd_nodes_size`, `node_offerings`, `node_templates`, `cni_configuration_id`, `cni_config_details`, `as_number`는 CloudStack 4.19의 `createKubernetesCluster` 인자에 없습니다. `docker_registry_*`는 이 CloudStack에서 꺼져 있는 실험 기능입니다. `state`도 적지 않습니다. 노드 장애 실험에서 VM을 멈추면 클러스터 상태가 바뀌는데, 적어 두면 `plan`에 차이가 생깁니다.
- **방화벽 허용 범위(확인 필요)**: CKS가 만드는 6443·SSH 규칙의 허용 출발지는 생성 뒤 웹 UI의 public IP 방화벽 화면에서 확인합니다. public IP가 학내망 대역이라 학내망과 VPN에서만 닿을 것으로 예상합니다.

**State 관리**

- **로컬 state 하나**: 한 PC에서 한 사람만 apply하므로 원격 backend를 두지 않고 `deploy/cloudstack/terraform.tfstate`를 씁니다.
- **state 안의 비밀값**: kubeconfig(클러스터 관리자 인증서와 키)가 평문으로 들어갑니다. git에서 빼고, 복사하거나 공유하지 않습니다. 클러스터를 지우면 이 인증서도 쓸 수 없게 됩니다.
- **Terraform 밖에서 바꾸지 않을 것**: 클러스터 생성·삭제·크기 변경은 Terraform으로만 합니다. 노드 장애 실험의 VM 정지·시작은 웹 UI에서 하지만 Terraform이 관리하는 인자를 바꾸지 않습니다.

**`plan`으로 먼저 확인**

저장소 루트에서 실행합니다.

```sh
terraform -chdir=deploy/cloudstack init
terraform -chdir=deploy/cloudstack fmt -check
terraform -chdir=deploy/cloudstack validate
terraform -chdir=deploy/cloudstack plan -out=create.tfplan | tee "$OUT/terraform-plan.txt"
```

- **만들 것**: `cloudstack_ssh_keypair.cks`, `cloudstack_network.k8s`, `cloudstack_kubernetes_cluster.this` 3개이고, 바꾸거나 지울 것이 없습니다. kubeconfig data source는 apply 중에 읽는다고 나옵니다.
- **값**: `size = 3`, `noderootdisksize = 20`, `service_offering = "Medium"`, `kubernetes_version = "Kubernetes_1.32.5_with_Calico"`입니다.
- **비밀값**: 저장한 plan 출력에 키 값이 없는지 확인합니다.

**생성**

```sh
date -u +"cluster apply started=%Y-%m-%dT%H:%M:%SZ" | tee -a "$OUT/timeline.txt"
terraform -chdir=deploy/cloudstack apply create.tfplan
date -u +"cluster apply finished=%Y-%m-%dT%H:%M:%SZ" | tee -a "$OUT/timeline.txt"
terraform -chdir=deploy/cloudstack output api_ip
```

- **통과 기준**: apply가 성공하고, 웹 UI에서 클러스터가 Running, VM 4개가 Running입니다.
- **제한 시간 초과**: apply가 시간 초과로 실패해도 CloudStack은 계속 만들고 있을 수 있습니다. 바로 다시 apply하지 않고 12절을 따릅니다.

**삭제**

11절에서 실행합니다. `terraform destroy`와 같지만 지울 목록을 먼저 확인합니다.

```sh
terraform -chdir=deploy/cloudstack plan -destroy -out=destroy.tfplan
terraform -chdir=deploy/cloudstack apply destroy.tfplan
```

## 5. 클러스터 접속

**kubectl 1.32**

이 PC의 kubectl v1.37.2 대신 클러스터와 같은 1.32.5를 받아 따로 둡니다. sudo가 필요 없습니다.

```sh
mkdir -p ~/.local/k8s-1.32/bin
cd ~/.local/k8s-1.32/bin
curl -fLO https://dl.k8s.io/release/v1.32.5/bin/linux/amd64/kubectl
curl -fLO https://dl.k8s.io/release/v1.32.5/bin/linux/amd64/kubectl.sha256
echo "$(cat kubectl.sha256)  kubectl" | sha256sum --check
chmod +x kubectl
rm kubectl.sha256
cd -
```

**kubeconfig**

```sh
mkdir -p ~/.kube
(umask 077; terraform -chdir=deploy/cloudstack output -raw kubeconfig > ~/.kube/dku-cks.yaml)
```

- **대체 방법**: 웹 UI의 Kubernetes 클러스터 상세 화면에서도 kubeconfig 파일을 내려받을 수 있습니다. 내려받은 파일도 권한 600으로 `~/.kube/dku-cks.yaml`에 둡니다.

**학교 클라우드용 터미널**

kind 터미널과 섞이지 않게 터미널을 따로 열고 아래를 정합니다. 이 문서의 명령은 모두 이 터미널에서 저장소 루트를 기준으로 실행합니다.

```sh
export PATH=~/.local/k8s-1.32/bin:$PATH
export KUBECONFIG=~/.kube/dku-cks.yaml
OUT=~/cloud-test/<3절에서 만든 날짜>
API_IP=$(terraform -chdir=deploy/cloudstack output -raw api_ip)

# 노드 SSH: nssh <포트> <명령>
nssh() { p=$1; shift; ssh -i ~/.ssh/dku-cks -o StrictHostKeyChecking=accept-new -p "$p" cloud@"$API_IP" "$@"; }
```

**API 서버 경로**

```sh
ip route get "$API_IP"
grep 'server:' ~/.kube/dku-cks.yaml
curl -sk -o /dev/null -w '%{http_code}\n' "https://$API_IP:6443/version"
kubectl version
kubectl get nodes -o wide
```

**통과 기준**

- **경로**: `API_IP`로 가는 경로가 `tun0`입니다. 아니면 public IP가 분할 터널 범위 밖이므로, VPN 경로 설정에 그 대역을 더할지 사용자가 정합니다(13절).
- **kubeconfig**: `server`가 `https://<API_IP>:6443`입니다.
- **API 서버**: `/version`에 응답이 옵니다(200, 익명 접근을 막았다면 401이나 403).
- **버전**: `kubectl version`의 Client와 Server가 모두 v1.32.5이고 버전 차이 경고가 없습니다.
- **노드**: 4개 모두 Ready이고 control-plane 1개, worker 3개입니다.

**노드 이름과 SSH 포트**

CKS는 노드 이름을 VM 이름으로 정하므로 kind처럼 고정된 이름(`failure-detector-worker2`)을 쓸 수 없습니다. SSH 포트는 CKS 문서 기준으로 2222(control-plane)부터 노드마다 하나씩이며, 어느 포트가 어느 노드인지는 직접 확인합니다. 접속 사용자는 `cloud`입니다.

```sh
declare -A PORT
for p in 2222 2223 2224 2225; do
  PORT[$(nssh "$p" hostname)]=$p
done
declare -p PORT | tee "$OUT/ssh-ports.txt"
kubectl get nodes -o name

CP=$(kubectl get nodes -l node-role.kubernetes.io/control-plane -o jsonpath='{.items[0].metadata.name}')
kubectl get nodes -l '!node-role.kubernetes.io/control-plane' -o name
```

- **통과 기준**: 4개 포트 모두 접속되고, `hostname` 4개가 Kubernetes 노드 이름과 같습니다.
- **이후 명령**: 노드 이름이 `$NODE`이면 `nssh "${PORT[$NODE]}" <명령>`으로 그 노드에서 실행합니다.

**노드 점검**

kind 5절에서 `docker exec`로 하던 점검을 SSH로 합니다. 일반 사용자의 `PATH`에는 `/usr/sbin`이 없을 수 있어 도구 확인은 `sudo`로 합니다.

```sh
for n in "${!PORT[@]}"; do
  echo "== $n"
  nssh "${PORT[$n]}" '
    stat -fc %T /sys/fs/cgroup
    sudo -n sh -c "command -v tc nsenter crictl ctr systemd-run; modinfo -n sch_netem"
    ip -o link show | cut -d: -f2
    cat /sys/class/net/eth0/mtu
    df -h /
    timedatectl show -p NTPSynchronized --value
    sudo -n crictl info > /dev/null && echo crictl-ok'
done | tee "$OUT/node-check.txt"
```

- **cgroup**: `cgroup2fs`입니다. Agent는 cgroup v2만 읽으므로, 다른 값(`tmpfs`)이면 컨테이너 CPU·메모리를 수집할 수 없습니다. 미리 대비하지 않고, 이때 진행을 멈추고 12절에 따라 코드 문제로 고칩니다.
- **도구**: `tc`, `nsenter`, `crictl`, `ctr`, `systemd-run`의 경로와 `sch_netem` 모듈 경로가 나옵니다. 네트워크 지연·노드 장애 실험과 이미지 적재에 씁니다.
- **인터페이스**: 노드의 실제 인터페이스 이름(예상 `eth0`)과 Calico가 만든 인터페이스(`cali…`, `tunl0`이나 `vxlan.calico`)를 기록합니다. 7절의 `NODE_IFACE_EXCLUDE`와 네트워크 지연·노드 장애 실험 명령의 인터페이스 이름에 씁니다.
- **MTU**: `eth0`의 MTU가 `1450`입니다.
- **디스크**: root가 약 20GB입니다. 8GB이면 `noderootdisksize`가 반영되지 않은 것이므로 기록하고 12절의 "넣어 둔 이미지가 사라짐"을 미리 봅니다.
- **시계**: `NTPSynchronized`가 `yes`입니다. 노드 시계가 어긋나면 주입 시각과 탐지 시각을 비교할 수 없습니다.
- **권한**: `sudo`가 비밀번호 없이 되고 `crictl`이 런타임에 연결됩니다. 연결되지 않으면 `crictl -r unix:///run/containerd/containerd.sock`처럼 주소를 붙입니다.

**클러스터 점검**

```sh
kubectl get storageclass
kubectl describe node "$CP" | grep -A2 Taints
kubectl get pods -A -o wide
kubectl get ds -n kube-system calico-node -o jsonpath='{.spec.template.spec.containers[0].image}{"\n"}'
kubectl get ippools.crd.projectcalico.org -o jsonpath='{range .items[*]}{.metadata.name} {.spec.cidr} ipip={.spec.ipipMode} vxlan={.spec.vxlanMode}{"\n"}{end}'
kubectl get pod -n kube-system -l component=kube-controller-manager \
  -o jsonpath='{.items[0].spec.containers[0].command}' | tr ',' '\n' | grep -E 'node-monitor|eviction'
```

- **결과 쓰임**: 저장소 클래스, taint, Calico 버전·캡슐화 방식, 노드 장애 시간 설정은 7절의 각 항목에 씁니다. 마지막 명령에서 아무것도 나오지 않으면 kube-controller-manager의 기본값을 쓰는 것입니다.
- **Secret**: CKS는 `kube-system`에 CloudStack API 키가 든 Secret을 만듭니다(6절). `kubectl get secret -o yaml`, `kubectl describe secret`, `kubectl cluster-info dump`의 출력은 저장하지 않습니다.

## 6. 이미지 배포

네 구성 요소의 이미지는 GitHub 컨테이너 레지스트리에 있고, `deploy/k8s/` 매니페스트에 그 이름이 적혀 있습니다. 노드가 직접 내려받으므로 8절의 배포 전에 따로 할 일이 없습니다.

- **이미지**: `ghcr.io/yubinmoon/failure-detector/<이름>:v1.0`(`agent`, `collector`, `detector`, `dashboard`, `linux/amd64`)
- **조건**: 노드에서 외부 인터넷의 `ghcr.io`에 접속할 수 있어야 합니다.
- **받는 방식**: 매니페스트의 `imagePullPolicy`는 `IfNotPresent`라 노드에 같은 이름의 이미지가 있으면 그것을 쓰고, 없으면 레지스트리에서 받습니다.
- **외부 이미지**: Online Boutique 이미지와 CPU 부하 실험의 `busybox:1.36`도 노드가 외부 레지스트리에서 직접 받습니다.

**직접 빌드할 때 (선택)**

코드를 고쳤거나 레지스트리에서 이미지를 받을 수 없을 때만 따릅니다. 매니페스트에 적힌 이름과 태그로 빌드한 이미지를 `docker save`로 묶고, SSH로 노드마다 보내 containerd에 넣습니다(`ctr -n k8s.io images import`). Agent는 모든 노드에 뜨고 나머지 구성 요소도 어느 worker에 뜰지 모르므로 4개 노드 모두에 넣습니다.

```sh
docker build --target agent -t ghcr.io/yubinmoon/failure-detector/agent:v1.0 .
docker build --target collector -t ghcr.io/yubinmoon/failure-detector/collector:v1.0 .
docker build --target detector -t ghcr.io/yubinmoon/failure-detector/detector:v1.0 .
docker build --target dashboard -t ghcr.io/yubinmoon/failure-detector/dashboard:v1.0 .
docker save -o "$OUT/images.tar" \
  ghcr.io/yubinmoon/failure-detector/agent:v1.0 \
  ghcr.io/yubinmoon/failure-detector/collector:v1.0 \
  ghcr.io/yubinmoon/failure-detector/detector:v1.0 \
  ghcr.io/yubinmoon/failure-detector/dashboard:v1.0

nssh 2222 sudo ctr -n k8s.io images import - < "$OUT/images.tar"
nssh 2223 sudo ctr -n k8s.io images import - < "$OUT/images.tar"
nssh 2224 sudo ctr -n k8s.io images import - < "$OUT/images.tar"
nssh 2225 sudo ctr -n k8s.io images import - < "$OUT/images.tar"

# 노드마다 같은 이미지가 들어갔는지 IMAGE ID로 확인
nssh 2222 sudo crictl images | grep failure-detector
nssh 2223 sudo crictl images | grep failure-detector
nssh 2224 sudo crictl images | grep failure-detector
nssh 2225 sudo crictl images | grep failure-detector
```

- **통과 기준**: 4개 노드 모두에 이미지 4개가 있고, 같은 이미지의 IMAGE ID가 노드마다 같습니다.
- **이미 배포한 경우**: 아래 명령으로 Pod를 다시 만듭니다. 한 노드라도 빠뜨리면 그 노드의 Pod만 옛 이미지로 뜨므로 위 확인을 매번 합니다.

```sh
kubectl rollout restart -n monitoring ds/monitoring-agent
kubectl rollout restart -n monitoring deploy/metrics-collector
kubectl rollout restart -n monitoring deploy/detection-engine
kubectl rollout restart -n monitoring deploy/dashboard
```

**비밀값 처리**

- **레지스트리 토큰 없음**: 이미지가 공개되어 있어 로그인이나 `imagePullSecrets` 없이 받습니다. 필요한 비밀값은 SSH 개인키뿐이고 `~/.ssh`에만 둡니다.
- **클러스터 안의 CloudStack 키**: CKS는 CloudStack Kubernetes Provider가 쓰도록 계정에 `<계정 이름>-kubeadmin` 사용자를 만들고 그 API 키를 `kube-system`의 Secret에 넣습니다(CloudStack 4.19 소스 기준). 이 Secret의 내용을 출력하거나 기록 폴더에 저장하지 않습니다.

## 7. kind와 달라지는 설정

5절의 점검 결과로 정합니다. 매니페스트를 바꾸면 해당 구성 요소 문서의 "배포 구성"도 함께 고칩니다.

**노드 이름**

- **명령**: kind 명령의 `failure-detector-worker2` 같은 이름 대신 5절에서 확인한 노드 이름을 씁니다.
- **매니페스트**: 노드 이름을 적지 않습니다. 노드마다 다른 역할은 아래 라벨로 정합니다.

**노드 장애 실험 대상 노드**

- **이유**: 노드 장애 실험은 Collector, Detection Engine, Dashboard가 없는 worker에서 해야 합니다. 그 노드에 있으면 수집·판정·화면이 함께 멈춰 노드 장애와 관측 실패가 섞입니다.
- **방법**: 모니터링 매니페스트를 올리기 전에 worker 하나를 실험 대상으로 정해 라벨 `failure-detector/node-fault-target=true`를 붙입니다. 세 구성 요소는 이 라벨이 없는 노드에만 놓입니다([Metrics Collector 문서](../components/metrics-collector.md#노드-장애-실험-대상-노드)). 노드 지연 실험도 이 노드에서 합니다.
- **고르는 기준**: control-plane은 고르지 않습니다(9.6절). 영향 서비스를 보려면 이 노드에도 Online Boutique Pod가 있어야 하므로 배포 뒤 확인합니다.

```sh
FAULT_NODE=<노드 장애 실험 대상 worker>
kubectl label node "$FAULT_NODE" failure-detector/node-fault-target=true
```

- **확인**: 배포 뒤 `kubectl get pods -n monitoring -o wide`에서 `$FAULT_NODE`에는 Agent만 있습니다.

**저장소 클래스**

- **확인**: `kubectl get storageclass`. CloudStack 4.19 CKS 문서에는 볼륨 프로비저너(CSI) 설치가 나오지 않으므로 비어 있을 가능성이 큽니다(확인 필요).
- **기본 저장소 클래스가 있으면**: kind와 같이 PVC가 볼륨을 받으므로 더 할 일이 없습니다.
- **없으면**: [Metrics Collector 문서](../components/metrics-collector.md#저장소-클래스가-없을-때)대로 `local` PersistentVolume을 직접 만듭니다. Deployment와 PVC는 kind와 같고 `deploy/cloudstack/collector-pv.yaml` 하나만 더 적용합니다(8절). 배포 전에 아래를 합니다.
  1. `$FAULT_NODE`가 아닌 worker 하나를 골라 라벨 `failure-detector/collector-data=true`를 붙입니다.
  2. 그 노드에 Collector 사용자(UID·GID 65532) 소유로 디렉터리를 만듭니다. kubelet은 이 디렉터리를 만들지 않고, root 소유이면 Collector가 DB 파일을 만들지 못합니다.

```sh
COLLECTOR_NODE=<Collector를 둘 worker, $FAULT_NODE가 아닌 것>
kubectl label node "$COLLECTOR_NODE" failure-detector/collector-data=true
nssh "${PORT[$COLLECTOR_NODE]}" sudo install -d -o 65532 -g 65532 -m 700 /var/lib/failure-detector
```

- **확인**: 배포 뒤 `kubectl get pv collector-data`와 `kubectl get pvc -n monitoring collector-data`가 Bound이고, Collector Pod가 `$COLLECTOR_NODE`에 있습니다.

**Calico 인터페이스와 `NODE_IFACE_EXCLUDE`**

- **시작 값**: kind와 같은 `lo,veth,cali,tunl,vxlan`입니다. Agent는 인터페이스 이름이 이 값 중 하나로 시작하면 뺍니다.
- **확인**: kind [7.2절](kind-test.md#72-collector에-쌓인-값)의 "노드 인터페이스" 명령 결과에 노드의 실제 인터페이스(예상 `eth0`)만 남는지 봅니다. 5절에서 다른 가상 인터페이스(예: `docker0`, `kube-ipvs0`)가 보였다면 그 접두어를 더합니다.
- **Calico 버전**: kind는 v3.33.1, CKS는 ISO에 들어 있는 버전입니다. 5절에서 확인한 버전과 캡슐화 방식(IPIP면 `tunl0`, VXLAN이면 `vxlan.calico`)을 기록합니다. 연결 차단 실험의 NetworkPolicy 동작을 다시 확인하는 이유이기도 합니다.

**cgroup과 Agent 권한**

- **cgroup**: 5절에서 `cgroup2fs`인지 봅니다. 경로(`kubepods.slice/…`)는 Agent가 탐색하므로 설정이 필요 없고, kind 7.2절의 누락 사유에 `MISSING_REASON_CGROUP_NOT_FOUND`가 없는지로 확인합니다. 문제가 나오면 그때 Agent를 고칩니다.
- **Agent 권한**: `deploy/k8s/agent.yaml`의 `hostPID`와 capability를 그대로 씁니다. 매니페스트는 capability를 모두 뺀 뒤 [서비스 토폴로지](../components/bonus-topology.md)의 소켓 읽기에 필요한 `SYS_ADMIN`, `SYS_PTRACE`만 더합니다. CKS 노드는 CloudStack SystemVM 템플릿(Debian 계열)으로 만들어져 kind 노드와 보안 설정(AppArmor 등)이 다를 수 있습니다. 누락 사유에 `MISSING_SOURCE_POD_NETNS`나 `MISSING_REASON_READ_ERROR`가 나오면(연결 데이터의 `connections` 사유 포함) Agent 로그(`pod sockets read failed` 포함)와 함께 기록하고 필요한 capability만 더합니다.

**control-plane toleration**

- **확인**: 5절의 `kubectl describe node "$CP"` 결과에서 Taints를 봅니다. CKS는 시작 과정에서 control-plane에 taint를 겁니다. kubeadm 기본값(`node-role.kubernetes.io/control-plane:NoSchedule`)이면 kind와 같은 toleration으로 Agent가 control-plane에도 뜹니다. 다르면 그 taint를 허용하도록 고칩니다.
- **통과 기준**: Agent가 4개 노드에 하나씩 뜹니다.

**`frontend-external`**

- **차이**: CKS는 isolated network에서 CloudStack Kubernetes Provider를 함께 설치합니다(CloudStack 4.19 소스 기준). 그래서 kind에서 Pending이던 `frontend-external`(LoadBalancer)이 실제 public IP와 부하 분산·방화벽 규칙을 받을 수 있습니다(확인 필요).
- **처리**: 테스트에는 쓰지 않습니다. IP를 받으면 public IP 사용량이 1 늘고 학내망에 frontend가 열리므로 그대로 둘지 13절에서 정합니다. 정리할 때는 `boutique` namespace를 먼저 지워 규칙과 IP가 반환되게 합니다.

**Kubernetes 1.32**

- **API 호환**: 매니페스트가 1.33 이후에만 있는 필드를 쓰지 않았는지 적용 전에 서버에서 검사합니다(8절의 `--dry-run=server`).
- **노드 장애 시간**: 1.32의 kube-controller-manager는 노드 상태 유예 시간(`--node-monitor-grace-period`) 기본값이 50초입니다(1.31까지는 40초). Pod에는 `node.kubernetes.io/unreachable`·`not-ready` toleration 300초가 기본으로 붙습니다. CKS가 이 값을 바꾸었는지 5절의 kube-controller-manager 인자와 Pod의 `spec.tolerations`로 확인하고, 노드 장애 실험의 해제 시점 계산에 씁니다.
- **다른 namespace**: CKS가 설치하는 `kubernetes-dashboard` 같은 namespace는 `TARGET_NAMESPACES=boutique` 밖이라 서비스로 판정하지 않습니다.

**설정값**

- **주소·판정 대상**: `COLLECTOR_ADDR`, `DETECTOR_ADDR`, `TARGET_NAMESPACES`는 kind와 같습니다.
- **기준값과 연속 횟수**: 기본값으로 시작하고 8절의 정상 상태 측정으로 정합니다.

## 8. 배포 확인과 정상 상태 측정

**배포**

```sh
kubectl create namespace boutique
kubectl apply -n boutique -f https://raw.githubusercontent.com/GoogleCloudPlatform/microservices-demo/v0.10.7/release/kubernetes-manifests.yaml
kubectl wait -n boutique --for=condition=available deploy --all --timeout=15m
kubectl get svc -n boutique frontend-external

kubectl apply --dry-run=server -f deploy/k8s/
kubectl apply -f deploy/k8s/
kubectl apply -f deploy/cloudstack/collector-pv.yaml   # 저장소 클래스가 없을 때만
kubectl rollout status -n monitoring deploy/metrics-collector
kubectl rollout status -n monitoring deploy/detection-engine
kubectl rollout status -n monitoring deploy/dashboard
kubectl rollout status -n monitoring ds/monitoring-agent
kubectl get pods -A -o wide > "$OUT/placement.txt"
```

- **매니페스트**: `deploy/k8s/`는 kind와 같은 파일입니다. 적용 전에 7절의 라벨과 디렉터리가 준비되어 있어야 합니다.
- **앱 파일**: kind와 같이 공식 매니페스트를 그대로 씁니다.
- **이미지 받기 실패**: Online Boutique나 모니터링 Pod가 `ImagePullBackOff`이면 노드의 외부 접속 문제이므로 12절을 봅니다.

**배포 확인**

kind 문서 [7절](kind-test.md#7-배포-확인)의 port-forward를 열고 7.1~7.5를 그대로 하되, 숫자를 이 클러스터에 맞춥니다.

- **Pod 배치(7.1)**: Agent가 노드 4개(control-plane 포함)에 하나씩 뜹니다. Online Boutique Pod 12개는 worker 3개에 나뉩니다.
- **Collector에 쌓인 값(7.2)**: 노드 수집 데이터와 Heartbeat가 4개 노드 모두 있고, 노드 사이 경로는 12개(노드 4개 × 다른 노드 3개)입니다.
- **판정(7.3)과 화면(7.4)**: 노드 4개, 서비스 12개가 모두 UP입니다. 노드 카드 4개가 스크롤 없이 보이는지 1920×1080 창에서 다시 봅니다.
- **응답 시간(7.4)**: port-forward가 VPN과 API 서버를 거치므로 `curl`로 잰 시간이 kind보다 길 수 있습니다. Dashboard의 `QUERY_TIMEOUT`(2s)은 클러스터 안의 조회에만 걸리므로 화면 응답 시간과 따로 기록합니다.
- **기록 유지(7.5)**: `local` 볼륨을 쓰면 Collector가 `$COLLECTOR_NODE`에 다시 떠 기록이 남아야 합니다.

**관측 쪽 장애 테스트**

kind 문서 [9절](kind-test.md#9-관측-쪽-장애-테스트)을 한 번씩 다시 합니다. 9.3의 노드 이름은 `$FAULT_NODE`로 바꿉니다. 결과는 관측 실패와 대상 장애를 구분하는 근거로 씁니다.

**정상 상태 측정**

`loadgenerator`의 기본 부하만 둔 채 장애 없이 60분 둡니다. 노드 값과 RTT가 여기서 처음 의미가 있으므로 kind보다 길게 둡니다. Collector 조회는 응답 크기 때문에 15분씩 나눠 받은 뒤 합칩니다.

```sh
START=<측정 시작 시각, 예: 2026-12-01T03:00:00Z>
S=$(date -u -d "$START" +%s)
for i in 0 1 2 3; do
  FROM=$(date -u -d "@$((S + i * 900))" +%Y-%m-%dT%H:%M:%SZ)
  TO=$(date -u -d "@$((S + (i + 1) * 900))" +%Y-%m-%dT%H:%M:%SZ)
  grpcurl -plaintext -max-msg-sz 67108864 -import-path proto -proto detection/collector.proto \
    -d "{\"from\":\"$FROM\",\"to\":\"$TO\"}" 127.0.0.1:9000 detection.Collector/Query > "$OUT/normal-$i.json"
done
jq -s '{reports: map(.reports // [] | .[]), nodeProbes: map(.nodeProbes // [] | .[]),
        probes: map(.probes // [] | .[]), containers: map(.containers // [] | .[])}' \
  "$OUT"/normal-?.json > "$OUT/normal-60m.json"
N="$OUT/normal-60m.json"

# 노드별 CPU·메모리 사용률(%)
for m in cpuPercent memoryPercent; do
  jq -r --arg m "$m" '[.reports[] | select(.[$m] != null) | {k: .node, v: .[$m]}]
    | group_by(.k)[] | (map(.v) | sort) as $v
    | "\(.[0].k)\t\($m)\tmedian=\($v[$v|length/2|floor])\tp95=\($v[$v|length*0.95|floor])\tmax=\($v[-1])"' "$N"
done

# 경로별 TCP 연결 시간(ms)
jq -r '[.nodeProbes[] | select(.tcpResult == "PROBE_RESULT_OK" and .tcpLatencyMs != null)
  | {k: (.node + ">" + .targetNode), v: .tcpLatencyMs}]
  | group_by(.k)[] | (map(.v) | sort) as $v
  | "\(.[0].k)\tmedian=\($v[$v|length/2|floor])\tp95=\($v[$v|length*0.95|floor])\tmax=\($v[-1])"' "$N"

# 성공하지 않은 노드 사이 측정
jq '[.nodeProbes[] | select(.tcpResult != "PROBE_RESULT_OK")] | group_by(.tcpResult) | map({result: .[0].tcpResult, count: length})' "$N"
```

- **서비스 값**: kind 문서 [8절](kind-test.md#8-정상-상태-측정)의 서비스별 응답 지연·CPU 명령을 `"$N"`에 그대로 실행합니다.
- **오탐**: kind 8절의 명령으로 60분 동안 열린 장애를 봅니다. 0건이어야 합니다.
- **노드 값**: control-plane은 etcd와 API 서버가 있어 worker보다 높을 수 있으므로 노드마다 따로 봅니다.
- **RTT**: 경로마다 중앙값·p95·최댓값과 실패 건수를 기록합니다. VM이 어느 물리 호스트에 있는지는 사용자 계정에서 알 수 없으므로 값만 기록합니다.
- **시스템 자체 부하와 DB 크기**: kind 8절과 같습니다. DB 크기는 `local` 볼륨이면 `nssh "${PORT[$COLLECTOR_NODE]}" sudo du -sh /var/lib/failure-detector`로 봅니다.

**기준값 조정 원칙**

kind 8절의 원칙에 아래를 더합니다.

- **노드 CPU·메모리**: 이제 실제 값이므로, 정상 p95가 기준값(90)에 가까우면 조정을 검토합니다. 정상 상태에서 이미 기준을 넘는 노드가 있으면 기준을 바꾸기 전에 그 노드의 Pod 배치와 사용량을 기록합니다.
- **노드 RTT**: 기준(`NODE_RTT_HIGH_MS`)은 정상 경로의 최댓값보다 충분히 크고 노드 지연 실험의 주입 지연(80ms)보다 작아야 합니다. 한 번씩 튀는 값은 연속 3회 조건으로 걸러지므로, 정상 상태에서 기준을 연속으로 넘은 적이 있을 때만 기준을 바꿉니다.
- **바꾸는 방법**: ConfigMap을 고친 뒤 `kubectl rollout restart -n monitoring deploy/detection-engine`으로 다시 시작합니다. 바꾼 값, 근거가 된 분포, 바꾼 시각을 기록하고 30분을 다시 측정해 오탐이 없는지 확인합니다.
- **실험 중에는 바꾸지 않음**: 장애 실험을 시작한 뒤에는 기준값을 바꾸지 않습니다. 바꿔야 하면 이전 회차 결과와 섞지 않고 처음부터 다시 합니다.

## 9. 장애 실험

### 9.1 공통 기록 규칙

kind 문서 [10.1절](kind-test.md#101-공통-기록-규칙)을 따르고 아래를 더합니다. 시각은 모두 UTC입니다.

- **반복**: 본 실험(CPU 부하, 서비스 전체 중지, 서비스 지연, 노드 지연, 수신 차단, VM 강제 정지)은 3회씩 합니다. 한계 확인(Pod 삭제의 짧은 중단, 한 쌍 차단)과 선택 실험(노드 네트워크 격리, 축출 확인)은 1회 이상 합니다. 결과에는 회차별 값과 최솟값·중앙값·최댓값을 적습니다.
- **파일 이름**: `$OUT/cpu-load-r1-incidents.jsonl`처럼 실험 이름(kind 10.1절의 `EXP`)과 회차를 붙입니다.
- **회차 사이**: 모든 서비스·노드가 UP으로 30초 넘게 안정된 뒤 다음 회차를 시작합니다. 노드 장애 실험 뒤에는 모든 Pod가 Ready가 되고 2분 넘게 안정된 뒤 시작합니다.
- **시계 차이**: 주입·해제 시각은 이 PC의 시계로, 탐지·복구 시각은 Detection Engine이 놓인 노드의 시계로 남습니다. 실험하는 날 처음과 노드 장애 실험 회차마다 아래 명령으로 차이를 기록합니다. SSH 왕복 시간이 섞이므로 1초보다 작은 차이는 구분하지 않습니다.

```sh
for n in "${!PORT[@]}"; do
  echo "$n local=$(date -u +%s.%N) node=$(nssh "${PORT[$n]}" date -u +%s.%N)"
done | tee -a "$OUT/clock.txt"
```

- **장애 기록 저장**: 장애 기록은 Detection Engine의 로그와 메모리에만 있습니다. Detection Engine이 다시 시작하면 메모리의 기록이 비므로, 회차가 끝날 때마다 kind 10.1절의 명령으로 바로 저장합니다.
- **예상 지연**: kind 10.1절과 같습니다(측정값 규칙은 탐지·복구 약 10~20초, Heartbeat 규칙은 탐지 약 15~25초·복구 5초 이내). 계산 근거는 [Detection Engine 문서](../components/detection-engine.md#예상-탐지-지연)에 있습니다.

### 9.2 서비스 CPU 부하

kind 문서 [10.2절](kind-test.md#102-서비스-cpu-부하)과 대상(`frontend`), 기대 결과, 복구 조건이 같습니다.

- **부하 Pod 위치**: 부하 Pod에는 CPU limit이 없어 놓인 노드의 CPU(2코어)를 많이 쓸 수 있습니다. `frontend`와 같은 노드에 놓이면 그 노드의 다른 서비스까지 느려져 결과가 섞이므로, `frontend`도 모니터링 구성 요소도 없는 worker에 고정합니다.

```sh
kubectl get pod -n boutique -l app=frontend -o wide
LOAD_NODE=<frontend와 모니터링 구성 요소가 없는 worker>

date -u +"cpu-load injected_at=%Y-%m-%dT%H:%M:%SZ"
kubectl run cpu-load -n default --image=busybox:1.36 --restart=Never \
  --overrides="{\"apiVersion\":\"v1\",\"spec\":{\"nodeSelector\":{\"kubernetes.io/hostname\":\"$LOAD_NODE\"}}}" \
  --command -- sh -c \
  'for i in $(seq 1 16); do (while true; do wget -q -O /dev/null http://frontend.boutique.svc.cluster.local/; done) & done; wait'

# 해제
date -u +"cpu-load fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
kubectl delete pod -n default cpu-load
```

- **함께 볼 것**: 부하 Pod가 놓인 노드의 CPU가 90%를 넘으면 그 노드에 `cpu_high`가 열릴 수 있습니다. 대상 서비스가 아니라 부하 발생기 때문에 생긴 장애이므로 따로 적습니다.

### 9.3 Pod 중지

kind 문서 [10.3절](kind-test.md#103-pod-중지)의 서비스 전체 중지(본 실험)와 Pod 삭제(재시작 시간에 따른 차이)를 명령 그대로 합니다.

- **재시작 시간**: Medium VM에서는 `adservice`의 기동 시간이 kind와 다를 수 있습니다. 새 Pod가 Ready가 된 시각을 매번 적어 장애가 열리고 닫힌 시각과 함께 봅니다.
- **짧은 중단**: `productcatalogservice` Pod 삭제가 15초 안에 돌아와 탐지되지 않는지 다시 확인하고, 실제 공백 시간(삭제 명령부터 새 Pod Ready까지)을 함께 적습니다.

### 9.4 네트워크 지연

kind 문서 [10.4절](kind-test.md#104-네트워크-지연)과 지연 값, 기대 결과, 복구 조건이 같습니다. `docker exec` 대신 SSH로 노드에서 실행합니다.

**서비스 지연**

```sh
NODE=$(kubectl get pod -n boutique -l app=productcatalogservice -o jsonpath='{.items[0].spec.nodeName}')
P=${PORT[$NODE]}
POD_ID=$(nssh "$P" sudo crictl pods --namespace boutique --label app=productcatalogservice --state ready -q)
PID=$(nssh "$P" sudo crictl inspectp "$POD_ID" | jq -r .info.pid)

date -u +"pod-delay injected_at=%Y-%m-%dT%H:%M:%SZ"
nssh "$P" sudo nsenter -t "$PID" -n tc qdisc add dev eth0 root netem delay 150ms

# 해제
date -u +"pod-delay fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
nssh "$P" sudo nsenter -t "$PID" -n tc qdisc del dev eth0 root
```

- **PID 확인**: `crictl inspectp`의 출력 형식은 containerd 버전마다 다를 수 있습니다. `PID`가 숫자가 아니면 `nssh "$P" sudo crictl inspectp "$POD_ID" | jq .info`로 위치를 찾습니다.
- **인터페이스**: 여기의 `eth0`은 Pod 안의 인터페이스라 노드 인터페이스 이름과 관계없습니다.

**노드 지연**

7절에서 라벨을 붙인 노드 장애 실험 대상 worker에서 합니다. Collector, Detection Engine, Dashboard가 없는 노드입니다.

```sh
TARGET=$FAULT_NODE
TP=${PORT[$TARGET]}

date -u +"node-delay injected_at=%Y-%m-%dT%H:%M:%SZ"
nssh "$TP" sudo tc qdisc add dev eth0 root netem delay 80ms

# 해제
date -u +"node-delay fault_cleared_at=%Y-%m-%dT%H:%M:%SZ"
nssh "$TP" sudo tc qdisc del dev eth0 root
```

- **인터페이스**: `eth0`은 5절에서 확인한 노드의 실제 인터페이스 이름으로 바꿉니다.
- **기대 결과**: kind와 같고, 출발 노드가 3개(control-plane과 다른 worker 2개)입니다. 세 경로가 모두 3회 이어서 50ms를 넘어 `node:<TARGET>`에 `node_network_degraded` 하나가 열립니다.
- **SSH**: 지연을 거는 동안 SSH도 느려지지만 끊기지는 않습니다. 해제 뒤 `nssh "$TP" sudo tc qdisc show dev eth0`으로 지연이 남지 않았는지 확인합니다.
- **기준과의 간격**: 8절에서 잰 정상 RTT가 기준(50ms)보다 충분히 작은지 먼저 봅니다. 그렇지 않으면 주입 값과 기준을 8절 원칙대로 다시 정합니다.

### 9.5 서비스 간 연결 차단

kind 문서 [10.5절](kind-test.md#105-서비스-간-연결-차단)과 같은 구성입니다. cartservice로 들어오는 연결을 막는 본 실험(수신 차단)과, checkoutservice → cartservice 한 쌍만 막는 한계 확인(한 쌍 차단)을 kind와 같은 NetworkPolicy로 합니다.

- **Calico 동작 다시 확인**: CKS의 Calico 버전이 kind와 다르므로 kind에서 본 두 동작을 다시 봅니다. 노드에서 오는 연결(kubelet readiness)이 허용되어 ready가 true로 남는지, 정책을 적용하기 전에 맺어진 서비스 사이 연결이 끊기는지(확인 필요)입니다.
- **한 쌍 차단 해석**: 한 쌍 차단을 어떻게 다룰지는 13절에서 정합니다. 여기서는 kind와 같이 주문 요청이 실패한 근거와 그 시간의 Dashboard 화면을 함께 남기고, 해석은 그 결정을 따릅니다.
- **정책 정리**: 회차마다 `kubectl get networkpolicy -n boutique`로 남은 정책이 없는지 확인한 뒤 다음 회차를 시작합니다.

### 9.6 노드 장애

**대상 노드 고르기**

- **조건**: 7절에서 라벨을 붙인 worker(`$FAULT_NODE`)이고, Collector, Detection Engine, Dashboard가 없습니다. control-plane은 고르지 않습니다. API 서버가 멈추면 kubectl과 모든 Agent의 Pod 목록 조회가 함께 막혀 노드 장애와 다른 현상이 섞이기 때문입니다.
- **영향 서비스**: 대상 노드에 Online Boutique Pod가 있어야 영향 서비스 표시를 볼 수 있습니다. 모든 서비스가 복제본 1개이므로 대상 노드에 있는 서비스는 모두 영향을 받습니다.
- **기록**: 주입 전에 대상 노드의 Pod 목록을 저장합니다.

```sh
kubectl get pods -n monitoring -o wide
TARGET=$FAULT_NODE
TP=${PORT[$TARGET]}
kubectl get pods -A -o wide --field-selector spec.nodeName="$TARGET" > "$OUT/vm-stop-r1-pods-before.txt"
```

**Kubernetes 동작과 겹치지 않게 하기**

- **Kubernetes 시간표(1.32 기본값)**: 노드가 응답하지 않은 뒤 약 50초에 NotReady(상태 Unknown)가 되고, 그로부터 300초 뒤 일반 Pod를 내보내기 시작합니다. 주입부터 약 5분 50초입니다. DaemonSet Pod(Agent)는 내보내지 않습니다.
- **이 시스템의 탐지**: Heartbeat 규칙으로 약 15~25초에 탐지하므로 NotReady보다 먼저입니다. 결과에는 두 시각을 함께 적어 비교합니다.
- **해제 시점**: 본 실험(VM 강제 정지)은 주입 2분 뒤에 VM을 다시 시작합니다. VM 부팅과 kubelet 복구에 시간이 걸려도 Pod 축출 전에 노드가 돌아오게 하기 위해서입니다. 축출이 시작된 회차는 본 실험이 아니라 축출 확인(아래)으로 분류합니다.
- **실제 값으로 다시 계산**: 5절에서 CKS가 유예 시간이나 toleration을 바꾼 것을 찾으면 그 값으로 해제 시점을 다시 정합니다.

**관측 준비**

주입 전에 터미널 하나에서 노드 상태를 5초마다 기록합니다. Dashboard는 자동 갱신을 켜 두고, 장애가 열리면 자동 갱신을 끄고 판정 근거를 펼쳐 캡처합니다.

```sh
while true; do
  echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) $(kubectl get node "$TARGET" --no-headers | awk '{print $2}')"
  sleep 5
done | tee "$OUT/vm-stop-r1-node.log"
```

**VM 강제 정지(본 실험)**

```sh
date -u +"vm-stop injected_at=%Y-%m-%dT%H:%M:%SZ" | tee -a "$OUT/vm-stop-r1-times.txt"
# 바로 웹 UI에서 대상 VM을 강제 정지합니다.

# 2분 뒤 해제
date -u +"vm-stop fault_cleared_at=%Y-%m-%dT%H:%M:%SZ" | tee -a "$OUT/vm-stop-r1-times.txt"
# 바로 웹 UI에서 대상 VM을 시작합니다.
```

- **주입 방법**: CloudStack 웹 UI의 인스턴스 목록에서 대상 노드와 이름이 같은 VM을 골라 정지하고 강제 정지를 선택합니다. 일반 정지는 게스트 OS에 종료 신호를 보내 kubelet과 Agent가 정상 종료 절차를 밟으므로 갑작스러운 노드 장애와 다릅니다.
- **할 수 있는지(확인 필요)**: CloudStack 4.19 소스에서 CKS 노드는 삭제만 막고 정지는 막지 않습니다. 웹 UI에 정지 버튼이 없으면 노드 안에서 바로 전원을 끕니다(`nssh "$TP" sudo systemctl poweroff --force --force`). 이때는 CloudStack이 VM을 Stopped로 바꾸기까지 시간이 걸릴 수 있으므로, 다시 시작하기 전에 웹 UI에서 Stopped인지 확인합니다.
- **하지 않을 것**: 클러스터 화면의 클러스터 정지는 모든 노드를 멈추므로 누르지 않습니다. VM 삭제도 하지 않습니다.
- **주입 시각 교차 확인**: 웹 UI 이벤트의 VM 정지·시작 시각을 함께 적습니다. 탐지 지연은 `date -u`로 남긴 시각으로 계산하고, 이벤트 시각과의 차이를 기록합니다.
- **기대 결과**:
  - Heartbeat가 `STALE_AFTER`(20s)를 넘겨 `node_unreachable`이 열립니다. VM이 꺼져 다른 노드 3개에서 대상 노드로 보낸 TCP 측정이 모두 `timeout`이나 `error`이므로 UNREACHABLE(critical)입니다.
  - 장애는 노드에 하나만 열리고 `node_network_degraded`는 따로 열리지 않습니다. 근거에 영향 서비스 목록이 있습니다.
  - 대상 노드에만 인스턴스가 있는 서비스는 SUSPECTED입니다.
  - 약 50초 뒤 Kubernetes가 노드를 NotReady로 바꿉니다. CloudStack의 클러스터 상태는 Alert로 바뀌었다가 VM이 다시 Running이 되면 돌아올 수 있습니다.
- **함께 볼 것**: 대상 노드의 서비스를 부르는 다른 서비스(예: `frontend`)는 요청이 실패해도 자기 헬스체크가 성공하면 UP으로 남습니다. 한 쌍 차단과 같은 한계이므로 호출하는 쪽 로그와 함께 기록합니다.
- **복구 조건**: VM이 부팅하고 kubelet이 Agent Pod를 다시 띄워 Heartbeat가 오면 다음 판정(5초 안)에 닫힙니다. 복구 근거에 "Agent 재시작 (started_at …)"이 남습니다.
- **복구 지연 나누기**: `recovered_at − fault_cleared_at`에는 VM 부팅 시간이 들어갑니다. 아래 시각을 함께 적어 클라우드·Kubernetes가 걸린 시간과 이 시스템이 걸린 시간을 나눕니다.
  - VM 시작 요청(`fault_cleared_at`)과 VM Running(웹 UI 이벤트)
  - 노드 Ready(`vm-stop-r1-node.log`)
  - 다시 뜬 Agent의 첫 Heartbeat 수신 시각(아래 명령)
  - 장애가 닫힌 시각(`recovered_at`)

```sh
FROM=<fault_cleared_at>
grpcurl -plaintext -import-path proto -proto detection/collector.proto \
  -d "{\"from\":\"$FROM\"}" 127.0.0.1:9000 detection.Collector/Query \
  | jq --arg n "$TARGET" '[.heartbeats[] | select(.node == $n)] | first | {receivedAt, startedAt, seq}'
```

- **이어지는 장애**: 노드가 돌아오면 그 노드의 Online Boutique 컨테이너도 다시 시작합니다. 기동이 느린 서비스(`adservice` 등)는 헬스체크 실패가 3회 넘게 쌓여 `service_unavailable`이 잠깐 열릴 수 있습니다. 노드 복구 과정에서 생긴 실제 중단이므로 오탐이 아니라 이어진 장애로 적고 Pod Ready 시각과 함께 남깁니다.
- **회차 끝**: 노드 상태 기록을 멈추고, kind 10.1절의 명령으로 장애 기록을 저장하고, `kubectl get pods -A -o wide --field-selector spec.nodeName="$TARGET"`으로 Pod가 모두 돌아왔는지 봅니다. VM이 다른 물리 호스트에서 시작될 수 있으므로 노드 사이 RTT도 8절 명령으로 다시 봅니다.

**노드 네트워크 격리(선택)**

VM은 켜 둔 채 노드에서 나가는 패킷을 모두 버립니다. Pod가 다시 시작하지 않아 Heartbeat 규칙만의 복구 지연을 잴 수 있고, kind 문서 [11절](kind-test.md#11-노드-장애-사전-점검)과 같은 방법이라 두 환경을 비교할 수 있습니다. SSH도 끊기므로 노드 안에서 90초 뒤 스스로 풀리도록 먼저 예약한 뒤 겁니다.

```sh
date -u +"node-isolate injected_at=%Y-%m-%dT%H:%M:%SZ"
nssh "$TP" 'sudo systemd-run --on-active=90 /usr/sbin/tc qdisc del dev eth0 root && sudo tc qdisc add dev eth0 root netem loss 100%'
# SSH가 응답하지 않으면 Ctrl+C로 끊습니다. 90초 뒤 노드에서 스스로 풀립니다.
```

- **해제 시각**: 주입 시각 + 90초로 적습니다. `tc` 경로와 인터페이스 이름은 5절의 점검 결과로 바꿉니다.
- **기대 결과**: VM 강제 정지와 같이 UNREACHABLE과 영향 서비스 SUSPECTED입니다. 해제 뒤 Heartbeat가 다시 오면 5초 안에 닫히고, Agent가 다시 시작하지 않았으므로 복구 근거에 Agent 재시작이 없습니다. Agent가 큐에 보관한 수집 데이터가 다시 와 그래프의 빈 구간이 채워집니다.
- **안전 확인**: 90초가 지나도 SSH가 되지 않으면 해제 예약이 실패한 것이므로 웹 UI에서 VM을 재부팅합니다. `tc` 설정은 재부팅하면 사라집니다.

**축출 확인: Pod 축출과 겹치는 경우(선택, 한계 확인)**

- **방법**: VM 강제 정지와 같이 VM을 멈추고 7분 뒤 시작합니다. 축출된 Pod가 다른 worker로 옮겨 가 이후 배치가 바뀌므로 모든 실험의 마지막에 합니다.
- **볼 것**: 축출 시각, 다른 worker에서 새 Pod가 Ready가 된 시각, 그동안의 서비스 상태입니다. Detection Engine은 대상 노드의 마지막 수집 데이터에 있던 Pod를 관측 불가 인스턴스로 기억하므로, 새 Pod가 정상이어도 노드가 돌아올 때까지 서비스가 WARN으로 남을 수 있습니다. 실제 동작을 기록해 한계 분석에 씁니다.
- **자원(확인 필요)**: 남은 worker 2개에 Online Boutique Pod가 모두 들어가는지 `kubectl describe node`의 Allocated resources로 미리 봅니다. 들어가지 못해 Pending으로 남는 Pod도 기록합니다.

## 10. 기록 방법

kind 문서 [12절](kind-test.md#12-기록-방법)을 따르고 아래만 다릅니다.

- **보관 위치**: `~/cloud-test/<날짜>`(`$OUT`)입니다.
- **환경 기록에 더할 것**:
  - CloudStack 버전, zone, 서비스 오퍼링, CKS 버전 이름, 클러스터 생성에 걸린 시간(`timeline.txt`)
  - 노드 이름·역할과 SSH 포트(`ssh-ports.txt`), 노드 점검 결과(`node-check.txt`), Calico 버전과 캡슐화 방식
  - Collector 저장 방식(PVC 또는 `local` 볼륨), 노드 라벨(`kubectl get nodes -L failure-detector/node-fault-target,failure-detector/collector-data`), 구성 요소 배치(`placement.txt`)
  - 정상 상태의 노드 값·RTT 분포와, 기준값을 바꿨다면 그 근거
  - 시계 차이(`clock.txt`)
- **노드 장애 실험 기록에 더할 것**: 웹 UI 이벤트의 VM 정지·시작 시각, 노드 상태 기록(`vm-stop-rN-node.log`), VM Running·노드 Ready·첫 Heartbeat·복구 시각, 주입 전후 Pod 목록
- **화면 캡처**: 결과용 캡처는 이 환경에서 찍습니다. kind 12절의 목록에 노드 장애 화면(노드 UNREACHABLE, 영향 서비스 SUSPECTED, 판정 근거의 영향 서비스 목록)을 더합니다.
- **수치 구분**: 실험 결과의 지연·오탐·미탐 수치는 이 환경의 값만 씁니다. kind 값을 함께 적을 때는 참고용임을 밝힙니다.
- **비밀값**: kubeconfig, Terraform state, `kube-system`의 Secret, SSH 개인키, CloudStack API 키는 기록 폴더와 캡처에 넣지 않습니다. CloudStack 웹 UI를 캡처할 때 API 키가 보이는 화면은 찍지 않습니다.

## 11. 정리

실험과 기록을 마치면 바로 지웁니다. 클러스터가 계정의 CPU·메모리 한도를 모두 쓰기 때문입니다.

```sh
# 1. Online Boutique 삭제 (LoadBalancer가 받은 IP와 규칙 반환)
kubectl delete namespace boutique
kubectl get svc -A | grep LoadBalancer

# 2. 클러스터, 노드 네트워크, SSH 키 쌍 삭제
terraform -chdir=deploy/cloudstack plan -destroy -out=destroy.tfplan
terraform -chdir=deploy/cloudstack apply destroy.tfplan
terraform -chdir=deploy/cloudstack state list

# 3. 로컬 정리
rm ~/.kube/dku-cks.yaml
for p in 2222 2223 2224 2225; do ssh-keygen -R "[$API_IP]:$p"; done
```

- **LoadBalancer**: `grep` 결과가 비어 있습니다.
- **삭제 계획**: 지울 리소스가 `cloudstack_kubernetes_cluster.this`, `cloudstack_network.k8s`, `cloudstack_ssh_keypair.cks` 3개입니다.
- **state**: `state list`의 출력이 비어 있습니다.
- **CloudStack 확인(웹 UI)**:
  - Kubernetes 클러스터 목록이 비어 있습니다.
  - 인스턴스가 없습니다. 삭제됨(Destroyed) 상태로 남은 VM이 있으면 완전히 지워질(expunge) 때까지 할당량을 쓰는지 봅니다.
  - 네트워크는 원래 있던 공유 네트워크(`Shared Network`)만 남습니다. Terraform이 만든 `failure-detector-network`는 클러스터 삭제만으로는 지워지지 않으며, 위의 삭제 명령이 함께 지웁니다.
  - 할당된 public IP와 볼륨이 없고, 이 실험의 SSH 키 쌍이 없습니다.
  - 대시보드의 VM·CPU·메모리·저장소 사용량이 생성 전(0)으로 돌아왔습니다.
- **`kubeadmin` 사용자(확인 필요)**: CKS가 계정에 만든 `<계정 이름>-kubeadmin` 사용자와 그 API 키가 클러스터 삭제 뒤에도 남는지 봅니다. 남으면 지울지 사용자가 정합니다.
- **SSH 키**: `~/.ssh/dku-cks`는 다시 쓸 계획이 없으면 지웁니다.

## 12. 문제가 생겼을 때

kind 문서 [13절](kind-test.md#13-문제가-생겼을-때)의 순서(기록 → 코드 문제는 테스트 먼저 → 배포 설정 → 다시 배포)를 따릅니다. 다시 배포할 때는 `kind load docker-image` 대신 6절의 "직접 빌드할 때" 방법으로 4개 노드에 넣습니다. 아래는 학교 클라우드에서만 생기는 문제입니다.

- **VPN이 끊김**: `kubectl`, SSH, port-forward가 함께 멈춥니다. 클러스터 안의 수집과 판정은 계속되므로 이 시스템의 장애가 아닙니다. `dku-vpn` 컨테이너 상태와 `ip route get "$API_IP"`를 확인하고, 실험 중이었다면 그 회차는 버리고 다시 합니다. VPN 컨테이너를 다시 띄우는 일은 사용자가 합니다.
- **public IP가 VPN 경로 밖**: 5절의 경로가 `tun0`이 아니면 VPN 분할 터널에 그 대역을 더해야 합니다. VPN 설정을 바꾸는 일이므로 사용자가 정합니다.
- **할당량 부족으로 생성 실패**: 오류에 자원 한도가 나옵니다. 정지된 VM을 포함해 계정에 남은 VM이 없는지 웹 UI에서 확인합니다. 이 계획은 CPU·메모리 한도를 꽉 채우므로 VM이 하나라도 있으면 실패합니다.
- **이름을 찾지 못함**: `kubernetes_version`, `service_offering`, `zone`의 이름은 apply 때 ID로 바꾸므로 plan은 통과하고 apply에서 실패합니다. 웹 UI에 보이는 이름과 정확히 같게 고칩니다.
- **apply가 시간 초과로 실패**: CloudStack은 계속 만들고 있을 수 있고, provider는 이때 클러스터를 state에 tainted로 남길 수 있습니다. 바로 apply하면 지우고 다시 만들려 하므로 먼저 웹 UI에서 상태를 봅니다. Running이 되면 `terraform -chdir=deploy/cloudstack untaint cloudstack_kubernetes_cluster.this`를 실행하고 `plan`에 바뀌는 리소스가 없는지 확인합니다. Alert나 Error로 끝나면 다음 항목을 따릅니다.
- **CKS 생성 실패(Alert, Error)**: CKS 문서 기준으로 Alert는 VM은 만들었지만 이후 설정 단계에서 실패한 경우, Error는 VM을 만들지 못했거나 API 서버에 닿지 않는 경우입니다. 웹 UI의 클러스터 상세와 이벤트를 기록한 뒤 4절의 삭제 명령으로 지우고 다시 만듭니다. 같은 오류가 반복되면 관리 서버 로그가 필요하므로 학교 클라우드 관리자에게 문의합니다.
- **삭제 계획이 kubeconfig 읽기에서 실패**: kubeconfig data source는 클러스터가 Running일 때만 읽힙니다. 클러스터가 Alert나 Error이면 `plan -destroy`에 `-refresh=false`를 붙입니다.
- **삭제 뒤 자원이 남음**: LoadBalancer가 받은 IP나 규칙 때문에 network 삭제가 실패할 수 있습니다. 웹 UI에서 남은 public IP와 network를 확인해 사용자가 정리하고, 지워지지 않으면 관리자에게 문의합니다.
- **노드가 외부에 닿지 않음**: 모니터링, Online Boutique, busybox Pod가 `ImagePullBackOff`이면 `nssh <포트> curl -sI https://ghcr.io/v2/`(Online Boutique는 `https://us-central1-docker.pkg.dev/v2/`)로 노드의 외부 접속을 확인합니다. 막혀 있으면 관리자에게 문의하거나, 그 이미지도 6절 방법으로 노드에 넣습니다.
- **Collector가 뜨지 않음(`local` 볼륨)**: PVC가 Pending이면 PV 파일을 적용했는지, `$COLLECTOR_NODE`에 라벨이 있는지 봅니다. Pod가 `ContainerCreating`에서 멈추면 노드에 디렉터리가 없는 것입니다. 시작하자마자 DB를 열지 못해 종료하면 `nssh "${PORT[$COLLECTOR_NODE]}" sudo ls -ld /var/lib/failure-detector`로 소유자가 65532인지 봅니다.
- **넣어 둔 이미지가 사라짐**: 디스크 사용률이 kubelet의 이미지 정리 기준(기본 85%)을 넘으면 직접 빌드해 넣은 이미지라도 쓰지 않는 것은 지워집니다. 그 뒤 Pod를 다시 만들면 같은 이름의 레지스트리 이미지를 받아 고친 코드가 빠집니다. `df -h /`를 보고 6절로 다시 넣습니다.
- **노드 장애 실험 뒤 노드가 돌아오지 않음**: VM은 Running인데 노드가 NotReady이면 `nssh "$TP" sudo systemctl status kubelet containerd`로 확인합니다. 클러스터를 Terraform으로 다시 만드는 것은 마지막 수단이며, 그 회차 기록에 원인과 걸린 시간을 남깁니다.
- **SSH 접속 실패**: 웹 UI의 public IP 포트포워딩·방화벽 규칙에 2222~2225가 있는지, 클러스터에 키 쌍이 지정되었는지 봅니다. 키 쌍은 클러스터를 만들 때만 넣을 수 있으므로 빠졌다면 클러스터를 다시 만들어야 합니다.

## 13. 진행 전 정할 것

- **SSH 키**: 전용 키를 새로 만들어 Terraform으로 등록할지, 계정에 이미 등록된 키 쌍을 쓸지
- **kubeconfig 받는 방법**: Terraform data source(state에 평문 저장)와 웹 UI 내려받기 중 무엇을 쓸지
- **`frontend-external`**: 실제 public IP를 받으면 그대로 둘지, 실험 동안 이 Service만 지울지
- **VPN 경로**: public IP가 분할 터널 범위 밖이면 경로를 더할지
- **반복 횟수와 선택 실험**: 본 실험 3회가 알맞은지, 노드 네트워크 격리와 축출 확인을 할지
- **한 쌍 차단 처리**: 결정에 따라 한 쌍 차단 결과의 해석과 서술이 달라집니다.
- **클러스터 유지 기간**: 계정 할당량을 모두 쓰므로 언제 만들고 언제 지울지
