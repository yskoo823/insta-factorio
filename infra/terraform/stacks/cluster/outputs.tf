output "cluster_endpoint" {
  value = module.eks.cluster_endpoint
}

output "cluster_name" {
  value = module.eks.cluster_name
}

output "server_load_balancer" {
  value = kubernetes_service.insta_factorio.status[0].load_balancer[0].ingress[0].hostname
}

output "gateway_eip" {
  value = data.terraform_remote_state.persistent.outputs.eip_public_ip
}

output "db_address" {
  value = aws_db_instance.main.address
}
