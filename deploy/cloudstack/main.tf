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

resource "cloudstack_kubernetes_cluster" "this" {
  name               = var.cluster_name
  zone               = var.zone
  kubernetes_version = var.kubernetes_version
  service_offering   = var.service_offering
  size               = var.worker_count      # worker 수. control-plane은 기본 1개
  noderootdisksize   = var.node_root_disk_gb # provider 기본값이 8GB라 명시한다
  keypair            = cloudstack_ssh_keypair.cks.name
  # network_id를 비워 CKS가 isolated network, public IP, 방화벽·포트포워딩 규칙을 만들게 한다
}

# 클러스터가 Running이 된 뒤 kubeconfig를 읽는다. 값은 state에 평문으로 저장된다.
data "cloudstack_kubernetes_cluster_config" "this" {
  cluster_id = cloudstack_kubernetes_cluster.this.id
}
