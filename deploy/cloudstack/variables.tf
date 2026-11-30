variable "cluster_name" {
  description = "CKS 클러스터 이름. 노드(VM) 이름의 앞부분이 된다."
  type        = string
  default     = "failure-detector"
}

variable "zone" {
  description = "CloudStack zone 이름"
  type        = string
  default     = "DKU"
}

variable "network_offering" {
  description = "노드 네트워크의 네트워크 오퍼링 이름(Isolated, CKS용)"
  type        = string
  default     = "DefaultNetworkOfferingforKubernetesService"
}

variable "network_cidr" {
  description = "노드 네트워크의 주소 범위. CKS가 네트워크를 만들 때와 같은 값이다."
  type        = string
  default     = "192.168.0.0/24"
}

variable "kubernetes_version" {
  description = "CloudStack에 등록된 CKS 버전 이름"
  type        = string
  default     = "Kubernetes_1.32.5_with_Calico"
}

variable "service_offering" {
  description = "노드 VM의 서비스 오퍼링 이름(2코어, 4GiB)"
  type        = string
  default     = "Medium"
}

variable "worker_count" {
  description = "worker 노드 수. control-plane 1개와 합쳐 4대가 계정의 CPU·메모리 한도를 모두 쓴다."
  type        = number
  default     = 3
}

variable "node_root_disk_gb" {
  description = "노드 root disk 크기(GB). 오퍼링의 root disk와 같은 값이다."
  type        = number
  default     = 20
}

variable "keypair_name" {
  description = "CloudStack에 등록할 SSH 키 쌍 이름"
  type        = string
  default     = "failure-detector-cks"
}

variable "ssh_public_key_path" {
  description = "등록할 공개키 파일 경로. 개인키는 이 PC에만 둔다."
  type        = string
  default     = "~/.ssh/dku-cks.pub"
}
