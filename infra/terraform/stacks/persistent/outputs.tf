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

output "vpc_id" {
  value = module.vpc.vpc_id
}

output "private_subnets" {
  value = module.vpc.private_subnets
}

output "public_subnets" {
  value = module.vpc.public_subnets
}

output "private_route_table_ids" {
  value = module.vpc.private_route_table_ids
}

output "vpc_cidr" {
  value = var.vpc_cidr
}

output "db_address" {
  value = aws_db_instance.main.address
}

output "database_url" {
  value     = "postgres://insta_factorio:${var.db_password}@${aws_db_instance.main.address}:5432/insta_factorio"
  sensitive = true
}

output "cognito_user_pool_id" {
  value = aws_cognito_user_pool.main.id
}

output "cognito_client_id" {
  value = aws_cognito_user_pool_client.api.id
}
