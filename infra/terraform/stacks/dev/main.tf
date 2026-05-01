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

module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "~> 5.0"

  name = "${var.cluster_name}-vpc"
  cidr = var.vpc_cidr

  azs             = local.azs
  private_subnets = [for k, v in local.azs : cidrsubnet(var.vpc_cidr, 4, k)]
  public_subnets  = [for k, v in local.azs : cidrsubnet(var.vpc_cidr, 8, k + 48)]

  enable_nat_gateway      = true
  single_nat_gateway      = true # set to false for multi-AZ NAT HA
  enable_dns_hostnames    = true
  map_public_ip_on_launch = true

  # Required tags for the AWS Load Balancer Controller to discover subnets
  public_subnet_tags = {
    "kubernetes.io/role/elb" = 1
  }

  private_subnet_tags = {
    "kubernetes.io/role/internal-elb" = 1
  }

  tags = local.tags
}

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

module "eks" {
  source  = "terraform-aws-modules/eks/aws"
  version = "~> 20.0"

  cluster_name    = var.cluster_name
  cluster_version = var.cluster_version

  cluster_endpoint_public_access           = true
  enable_cluster_creator_admin_permissions = true

  node_security_group_additional_rules = {
    ingress_gateway_udp = {
      description              = "Allow UDP from gateway to Factorio pods"
      protocol                 = "udp"
      from_port                = 34197
      to_port                  = 34197
      type                     = "ingress"
      source_security_group_id = aws_security_group.gateway.id
    }
  }

  vpc_id     = module.vpc.vpc_id
  subnet_ids = module.vpc.private_subnets

  eks_managed_node_groups = {
    default = {
      instance_types = [var.node_instance_type]

      min_size     = var.node_min_size
      max_size     = var.node_max_size
      desired_size = var.node_desired_size
    }

    gateway = {
      instance_types = [var.node_instance_type]

      min_size     = 1
      max_size     = 1
      desired_size = 1

      labels = {
        role = "gateway"
      }

      iam_role_additional_policies = {
        eip_associate = aws_iam_policy.eip_associate.arn
      }

      vpc_security_group_ids = [aws_security_group.gateway.id]
      subnet_ids             = module.vpc.public_subnets
    }
  }

  tags = local.tags
}

data "aws_caller_identity" "current" {}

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

resource "aws_eks_access_entry" "cluster_admin" {
  cluster_name  = module.eks.cluster_name
  principal_arn = aws_iam_role.cluster_admin.arn
  type          = "STANDARD"
}

resource "aws_eks_access_policy_association" "cluster_admin" {
  cluster_name  = module.eks.cluster_name
  principal_arn = aws_iam_role.cluster_admin.arn
  policy_arn    = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"

  access_scope {
    type = "cluster"
  }
}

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

resource "aws_eks_access_entry" "eks_console_admin" {
  cluster_name  = module.eks.cluster_name
  principal_arn = aws_iam_user.eks_console_admin.arn
  type          = "STANDARD"
}

resource "aws_eks_access_policy_association" "eks_console_admin" {
  cluster_name  = module.eks.cluster_name
  principal_arn = aws_iam_user.eks_console_admin.arn
  policy_arn    = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"

  access_scope {
    type = "cluster"
  }
}

resource "aws_ecr_repository" "factorio" {
  name                 = "${var.cluster_name}/factorio"
  image_tag_mutability = "MUTABLE"

  image_scanning_configuration {
    scan_on_push = true
  }

  tags = local.tags
}

resource "helm_release" "prometheus" {
  name             = "prometheus"
  repository       = "https://prometheus-community.github.io/helm-charts"
  chart            = "kube-prometheus-stack"
  namespace        = "monitoring"
  create_namespace = true

  set {
    name  = "grafana.adminPassword"
    value = var.grafana_password
  }
}

resource "kubernetes_namespace" "factorio_sessions" {
  metadata {
    name = "factorio-sessions"
  }
}

resource "aws_ecr_repository" "server" {
  name                 = "${var.cluster_name}/server"
  image_tag_mutability = "MUTABLE"

  image_scanning_configuration {
    scan_on_push = true
  }

  tags = local.tags
}

resource "kubernetes_namespace" "insta_factorio" {
  metadata {
    name = "insta-factorio"
  }
}

resource "kubernetes_service_account" "insta_factorio" {
  metadata {
    name      = "insta-factorio"
    namespace = kubernetes_namespace.insta_factorio.metadata[0].name
  }
}

resource "kubernetes_role" "insta_factorio" {
  metadata {
    name      = "insta-factorio"
    namespace = kubernetes_namespace.factorio_sessions.metadata[0].name
  }
  rule {
    api_groups = [""]
    resources  = ["pods"]
    verbs      = ["create", "delete", "get", "update"]
  }
}

resource "kubernetes_role_binding" "insta_factorio" {
  metadata {
    name      = "insta-factorio"
    namespace = kubernetes_namespace.factorio_sessions.metadata[0].name
  }
  subject {
    kind      = "ServiceAccount"
    name      = kubernetes_service_account.insta_factorio.metadata[0].name
    namespace = kubernetes_namespace.insta_factorio.metadata[0].name
  }
  role_ref {
    api_group = "rbac.authorization.k8s.io"
    kind      = "Role"
    name      = kubernetes_role.insta_factorio.metadata[0].name
  }
}

resource "kubernetes_deployment" "insta_factorio" {
  metadata {
    name      = "insta-factorio"
    namespace = kubernetes_namespace.insta_factorio.metadata[0].name
  }
  spec {
    replicas = 1
    selector {
      match_labels = { app = "server" }
    }
    template {
      metadata {
        labels = { app = "server" }
      }
      spec {
        service_account_name = kubernetes_service_account.insta_factorio.metadata[0].name
        container {
          name  = "server"
          image = "${aws_ecr_repository.server.repository_url}:latest"
          port {
            container_port = 8080
          }
          env {
            name  = "GATEWAY_URL"
            value = "http://gateway.insta-factorio-gateway.svc.cluster.local:8081"
          }
        }
      }
    }
  }
}

resource "aws_security_group" "gateway" {
  name   = "${var.cluster_name}-gateway"
  vpc_id = module.vpc.vpc_id

  ingress {
    from_port   = 30000
    to_port     = 40000
    protocol    = "udp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    from_port   = 30000
    to_port     = 40000
    protocol    = "udp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = [var.vpc_cidr]
  }

  tags = local.tags
}

resource "aws_eip" "gateway" {
  domain = "vpc"
  tags   = local.tags
}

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

resource "aws_ecr_repository" "gateway" {
  name                 = "${var.cluster_name}/gateway"
  image_tag_mutability = "MUTABLE"

  image_scanning_configuration {
    scan_on_push = true
  }

  tags = local.tags
}

resource "kubernetes_namespace" "insta_factorio_gateway" {
  metadata {
    name = "insta-factorio-gateway"
  }
}

resource "kubernetes_daemonset" "eip_associate" {
  metadata {
    name      = "eip-associate"
    namespace = kubernetes_namespace.insta_factorio_gateway.metadata[0].name
  }
  spec {
    selector {
      match_labels = { app = "eip-associate" }
    }
    template {
      metadata {
        labels = { app = "eip-associate" }
      }
      spec {
        node_selector = { role = "gateway" }
        host_network  = true
        container {
          name  = "eip-associate"
          image = "amazon/aws-cli:latest"
          command = [
            "/bin/bash", "-c",
            <<-EOT
              TOKEN=$(curl -s -X PUT "http://169.254.169.254/latest/api/token" -H "X-aws-ec2-metadata-token-ttl-seconds: 21600")
              ENI_ID=$(curl -s -H "X-aws-ec2-metadata-token: $TOKEN" http://169.254.169.254/latest/meta-data/network/interfaces/macs/$(curl -s -H "X-aws-ec2-metadata-token: $TOKEN" http://169.254.169.254/latest/meta-data/mac)/interface-id)
              aws ec2 associate-address \
                --network-interface-id "$ENI_ID" \
                --allocation-id "$EIP_ALLOCATION_ID" \
                --region "$AWS_REGION" && sleep infinity
            EOT
          ]
          env {
            name  = "EIP_ALLOCATION_ID"
            value = aws_eip.gateway.id
          }
          env {
            name  = "AWS_REGION"
            value = var.region
          }
        }
      }
    }
  }
}

resource "kubernetes_deployment" "gateway" {
  metadata {
    name      = "gateway"
    namespace = kubernetes_namespace.insta_factorio_gateway.metadata[0].name
  }
  spec {
    replicas = 1
    selector {
      match_labels = { app = "gateway" }
    }
    strategy {
      type = "Recreate"
    }
    template {
      metadata {
        labels = { app = "gateway" }
      }
      spec {
        host_network = true
        node_selector = {
          role = "gateway"
        }
        container {
          name  = "gateway"
          image = "${aws_ecr_repository.gateway.repository_url}:latest"
          env {
            name  = "PORT_RANGE_START"
            value = "30000"
          }
          env {
            name  = "PORT_RANGE_END"
            value = "40000"
          }
        }
      }
    }
  }
}

resource "kubernetes_service" "gateway" {
  metadata {
    name      = "gateway"
    namespace = kubernetes_namespace.insta_factorio_gateway.metadata[0].name
  }
  spec {
    selector = { app = "gateway" }
    port {
      protocol    = "TCP"
      port        = 8081
      target_port = 8081
    }
  }
}

resource "kubernetes_service" "insta_factorio" {
  metadata {
    name      = "insta-factorio"
    namespace = kubernetes_namespace.insta_factorio.metadata[0].name
  }
  spec {
    type     = "LoadBalancer"
    selector = { app = "server" }
    port {
      protocol    = "TCP"
      port        = 80
      target_port = 8080
    }
  }
}
