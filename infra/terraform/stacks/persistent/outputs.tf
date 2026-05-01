output "saves_bucket" {
  value = aws_s3_bucket.saves.bucket
}

output "eip_allocation_id" {
  value = aws_eip.gateway.id
}

output "eip_public_ip" {
  value = aws_eip.gateway.public_ip
}

output "eip_associate_policy_arn" {
  value = aws_iam_policy.eip_associate.arn
}

output "ecr_factorio_url" {
  value = aws_ecr_repository.factorio.repository_url
}

output "ecr_server_url" {
  value = aws_ecr_repository.server.repository_url
}

output "ecr_gateway_url" {
  value = aws_ecr_repository.gateway.repository_url
}

output "cluster_admin_role_arn" {
  value = aws_iam_role.cluster_admin.arn
}

output "eks_console_admin_arn" {
  value = aws_iam_user.eks_console_admin.arn
}
