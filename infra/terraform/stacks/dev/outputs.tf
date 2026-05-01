output "cluster_name" {
  value = module.eks.cluster_name
}

output "cluster_endpoint" {
  value = module.eks.cluster_endpoint
}

output "cluster_certificate_authority_data" {
  value     = module.eks.cluster_certificate_authority_data
  sensitive = true
}

output "saves_bucket_name" {
  value = aws_s3_bucket.saves.bucket
}

output "factorio_repository_url" {
  value = aws_ecr_repository.factorio.repository_url
}

output "server_repository_url" {
  value = aws_ecr_repository.server.repository_url
}

output "gateway_repository_url" {
  value = aws_ecr_repository.gateway.repository_url
}

output "gateway_ip" {
  description = "Public IP for the gateway node — clients connect to this"
  value       = aws_eip.gateway.public_ip
}

output "configure_kubectl" {
  description = "Run this command to update your kubeconfig"
  value       = "aws eks update-kubeconfig --region ${var.region} --name ${module.eks.cluster_name}"
}
