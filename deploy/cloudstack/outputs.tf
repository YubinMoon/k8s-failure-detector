output "api_ip" {
  value = cloudstack_kubernetes_cluster.this.ip_address
}

output "kubeconfig" {
  value     = data.cloudstack_kubernetes_cluster_config.this.config_data
  sensitive = true # plan·apply 출력에 내용을 보이지 않는다
}
