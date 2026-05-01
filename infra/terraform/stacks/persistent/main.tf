locals {
  tags = {
    Project   = var.cluster_name
    ManagedBy = "terraform"
  }
}

data "aws_caller_identity" "current" {}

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
  image_tag_mutability = "MUTABLE"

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
