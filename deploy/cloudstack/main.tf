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
