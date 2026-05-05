locals {
  azs = slice(data.aws_availability_zones.available.names, 0, 3)

  tags = {
    Project   = var.cluster_name
    ManagedBy = "terraform"
  }
}

data "aws_availability_zones" "available" {
  filter {
    name   = "opt-in-status"
    values = ["opt-in-not-required"]
  }
}

data "aws_caller_identity" "current" {}

# VPC

module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "~> 5.0"

  name = "${var.cluster_name}-vpc"
  cidr = var.vpc_cidr

  azs             = local.azs
  private_subnets = [for k, v in local.azs : cidrsubnet(var.vpc_cidr, 4, k)]
  public_subnets  = [for k, v in local.azs : cidrsubnet(var.vpc_cidr, 8, k + 48)]

  enable_nat_gateway      = true
  single_nat_gateway      = true
  enable_dns_hostnames    = true
  map_public_ip_on_launch = true

  public_subnet_tags = {
    "kubernetes.io/role/elb" = 1
  }

  private_subnet_tags = {
    "kubernetes.io/role/internal-elb" = 1
  }

  tags = local.tags
}

# S3 bucket for Factorio saves

resource "aws_s3_bucket" "saves" {
  bucket = "${var.cluster_name}-saves-${var.region}"
  tags   = local.tags
}

resource "aws_s3_bucket_server_side_encryption_configuration" "saves" {
  bucket = aws_s3_bucket.saves.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_s3_bucket_public_access_block" "saves" {
  bucket                  = aws_s3_bucket.saves.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

# ECR repositories

resource "aws_ecr_repository" "factorio" {
  name                 = "${var.cluster_name}/factorio"
  image_tag_mutability = "IMMUTABLE"

  image_scanning_configuration {
    scan_on_push = true
  }

  tags = local.tags
}

resource "aws_ecr_repository" "server" {
  name                 = "${var.cluster_name}/server"
  image_tag_mutability = "MUTABLE"

  image_scanning_configuration {
    scan_on_push = true
  }

  tags = local.tags
}

resource "aws_ecr_repository" "gateway" {
  name                 = "${var.cluster_name}/gateway"
  image_tag_mutability = "MUTABLE"

  image_scanning_configuration {
    scan_on_push = true
  }

  tags = local.tags
}

# Gateway EIP — stable public IP for game clients

resource "aws_eip" "gateway" {
  domain = "vpc"
  tags   = local.tags
}

# IAM policy allowing gateway node to associate the EIP

resource "aws_iam_policy" "eip_associate" {
  name = "${var.cluster_name}-eip-associate"

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "ec2:AssociateAddress"
      Resource = "*"
    }]
  })

  tags = local.tags
}

# IAM role for cluster admin access

resource "aws_iam_role" "cluster_admin" {
  name = "ClusterAdmin"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { AWS = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:user/LocalAdmin" }
      Action    = "sts:AssumeRole"
    }]
  })

  tags = local.tags
}

resource "aws_iam_role_policy" "cluster_admin_eks" {
  name = "EKSFullAccess"
  role = aws_iam_role.cluster_admin.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "eks:*"
      Resource = "*"
    }]
  })
}

# IAM user for EKS console access

resource "aws_iam_user" "eks_console_admin" {
  name = "EKSConsoleAdmin"
  tags = local.tags
}

resource "aws_iam_user_policy" "eks_console_admin" {
  name = "EKSFullAccess"
  user = aws_iam_user.eks_console_admin.name

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "eks:*"
      Resource = "*"
    }]
  })
}

# Cognito

resource "aws_cognito_user_pool" "main" {
  name = var.cluster_name

  username_attributes      = ["email"]
  auto_verified_attributes = ["email"]

  password_policy {
    minimum_length    = 8
    require_lowercase = true
    require_numbers   = true
    require_uppercase = false
    require_symbols   = false
  }

  tags = local.tags
}

resource "aws_cognito_user_pool_client" "api" {
  name         = "${var.cluster_name}-api"
  user_pool_id = aws_cognito_user_pool.main.id

  generate_secret = false

  explicit_auth_flows = [
    "ALLOW_USER_PASSWORD_AUTH",
    "ALLOW_REFRESH_TOKEN_AUTH",
  ]
}

# RDS

resource "aws_security_group" "rds" {
  name   = "${var.cluster_name}-rds"
  vpc_id = module.vpc.vpc_id

  ingress {
    from_port   = 5432
    to_port     = 5432
    protocol    = "tcp"
    cidr_blocks = [var.vpc_cidr]
  }

  tags = local.tags
}

resource "aws_db_subnet_group" "main" {
  name       = var.cluster_name
  subnet_ids = module.vpc.private_subnets
  tags       = local.tags
}

resource "aws_db_instance" "main" {
  identifier        = var.cluster_name
  engine            = "postgres"
  engine_version    = "16"
  instance_class    = "db.t3.micro"
  allocated_storage = 20

  db_name  = "insta_factorio"
  username = "insta_factorio"
  password = var.db_password

  db_subnet_group_name   = aws_db_subnet_group.main.name
  vpc_security_group_ids = [aws_security_group.rds.id]

  skip_final_snapshot = true
  tags                = local.tags
}
