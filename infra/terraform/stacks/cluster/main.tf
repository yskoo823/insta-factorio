locals {
  tags = {
    Project   = var.cluster_name
    ManagedBy = "terraform"
  }
}

data "terraform_remote_state" "persistent" {
  backend = "s3"
  config = {
    bucket  = var.persistent_state_bucket
    key     = "persistent/terraform.tfstate"
    region  = var.region
    profile = "terraform"
  }
}

resource "aws_security_group" "gateway" {
  name   = "${var.cluster_name}-gateway"
  vpc_id = data.terraform_remote_state.persistent.outputs.vpc_id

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
    cidr_blocks = [data.terraform_remote_state.persistent.outputs.vpc_cidr]
  }

  tags = local.tags
}

module "eks" {
  source  = "terraform-aws-modules/eks/aws"
  version = "~> 20.0"

  cluster_name    = var.cluster_name
  cluster_version = var.cluster_version

  cluster_endpoint_public_access           = true
  enable_cluster_creator_admin_permissions = false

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

  vpc_id     = data.terraform_remote_state.persistent.outputs.vpc_id
  subnet_ids = data.terraform_remote_state.persistent.outputs.private_subnets

  eks_managed_node_groups = {
    server = {
      instance_types = [var.node_instance_type]

      min_size     = 1
      max_size     = 2
      desired_size = 1

      labels = {
        role = "server"
      }

      iam_role_additional_policies = {
        s3_saves_rw = aws_iam_policy.s3_saves_rw.arn
      }
    }

    sessions = {
      instance_types = [var.node_instance_type]

      min_size     = var.node_min_size
      max_size     = var.node_max_size
      desired_size = var.node_desired_size

      labels = {
        role = "sessions"
      }

      iam_role_additional_policies = {
        s3_saves_rw = aws_iam_policy.s3_saves_rw.arn
      }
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
        eip_associate = data.terraform_remote_state.persistent.outputs.eip_associate_policy_arn
      }

      vpc_security_group_ids = [aws_security_group.gateway.id]
      subnet_ids             = data.terraform_remote_state.persistent.outputs.public_subnets
    }
  }

  tags = local.tags
}

resource "aws_vpc_endpoint" "s3" {
  vpc_id            = data.terraform_remote_state.persistent.outputs.vpc_id
  service_name      = "com.amazonaws.${var.region}.s3"
  vpc_endpoint_type = "Gateway"
  route_table_ids   = data.terraform_remote_state.persistent.outputs.private_route_table_ids
  tags              = local.tags
}

resource "aws_iam_policy" "s3_saves_rw" {
  name = "${var.cluster_name}-s3-saves-rw"

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Action = [
        "s3:GetObject",
        "s3:ListBucket",
        "s3:PutObject",
        "s3:DeleteObject",
      ]
      Resource = [
        "arn:aws:s3:::${data.terraform_remote_state.persistent.outputs.saves_bucket}",
        "arn:aws:s3:::${data.terraform_remote_state.persistent.outputs.saves_bucket}/*",
      ]
    }]
  })

  tags = local.tags
}

data "aws_caller_identity" "current" {}

resource "aws_eks_access_entry" "terraform_role" {
  cluster_name  = module.eks.cluster_name
  principal_arn = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:role/TerraformRole"
  type          = "STANDARD"
}

resource "aws_eks_access_policy_association" "terraform_role" {
  cluster_name  = module.eks.cluster_name
  principal_arn = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:role/TerraformRole"
  policy_arn    = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"

  access_scope {
    type = "cluster"
  }

  depends_on = [aws_eks_access_entry.terraform_role]
}

resource "aws_eks_access_entry" "cluster_admin" {
  cluster_name  = module.eks.cluster_name
  principal_arn = data.terraform_remote_state.persistent.outputs.cluster_admin_role_arn
  type          = "STANDARD"
}

resource "aws_eks_access_policy_association" "cluster_admin" {
  cluster_name  = module.eks.cluster_name
  principal_arn = data.terraform_remote_state.persistent.outputs.cluster_admin_role_arn
  policy_arn    = "arn:aws:eks::aws:cluster-access-policy/AmazonEKSClusterAdminPolicy"

  access_scope {
    type = "cluster"
  }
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

  set {
    name  = "grafana.sidecar.datasources.defaultDatasourceEnabled"
    value = "false"
  }

  set {
    name  = "grafana.nodeSelector.role"
    value = "server"
  }

  set {
    name  = "prometheus.prometheusSpec.nodeSelector.role"
    value = "server"
  }

  set {
    name  = "alertmanager.alertmanagerSpec.nodeSelector.role"
    value = "server"
  }

  set {
    name  = "prometheusOperator.nodeSelector.role"
    value = "server"
  }

  set {
    name  = "kube-state-metrics.nodeSelector.role"
    value = "server"
  }

  depends_on = [aws_eks_access_policy_association.terraform_role]
}

resource "kubernetes_config_map" "grafana_datasource_prometheus" {
  metadata {
    name      = "grafana-datasource-prometheus"
    namespace = "monitoring"
    labels = {
      grafana_datasource = "1"
    }
  }
  data = {
    "prometheus.yaml" = <<-EOT
      apiVersion: 1
      datasources:
        - name: Prometheus
          type: prometheus
          url: http://prometheus-kube-prometheus-prometheus.monitoring.svc.cluster.local:9090
          access: proxy
          isDefault: true
    EOT
  }
  depends_on = [helm_release.prometheus]
}

resource "kubernetes_config_map" "grafana_datasource_loki" {
  metadata {
    name      = "grafana-datasource-loki"
    namespace = "monitoring"
    labels = {
      grafana_datasource = "1"
    }
  }
  data = {
    "loki.yaml" = <<-EOT
      apiVersion: 1
      datasources:
        - name: Loki
          type: loki
          url: http://loki.monitoring.svc.cluster.local:3100
          access: proxy
          isDefault: false
    EOT
  }
  depends_on = [helm_release.loki]
}

resource "helm_release" "loki" {
  name             = "loki"
  repository       = "https://grafana.github.io/helm-charts"
  chart            = "loki-stack"
  namespace        = "monitoring"
  create_namespace = true

  set {
    name  = "grafana.enabled"
    value = "false"
  }

  set {
    name  = "prometheus.enabled"
    value = "false"
  }

  set {
    name  = "grafana.sidecar.datasources.enabled"
    value = "false"
  }

  set {
    name  = "loki.nodeSelector.role"
    value = "server"
  }

  depends_on = [aws_eks_access_policy_association.terraform_role]
}

resource "kubernetes_namespace" "factorio_sessions" {
  metadata {
    name = "factorio-sessions"
  }

  depends_on = [aws_eks_access_policy_association.terraform_role]
}

resource "kubernetes_namespace" "insta_factorio" {
  metadata {
    name = "insta-factorio"
  }

  depends_on = [aws_eks_access_policy_association.terraform_role]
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
    verbs      = ["create", "delete", "get", "list", "update", "watch"]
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

resource "kubernetes_service_account" "factorio_session" {
  metadata {
    name      = "factorio-session"
    namespace = kubernetes_namespace.factorio_sessions.metadata[0].name
  }
}

resource "kubernetes_role" "factorio_session" {
  metadata {
    name      = "factorio-session"
    namespace = kubernetes_namespace.factorio_sessions.metadata[0].name
  }
  rule {
    api_groups = [""]
    resources  = ["pods/status"]
    verbs      = ["patch"]
  }
}

resource "kubernetes_role_binding" "factorio_session" {
  metadata {
    name      = "factorio-session"
    namespace = kubernetes_namespace.factorio_sessions.metadata[0].name
  }
  subject {
    kind      = "ServiceAccount"
    name      = kubernetes_service_account.factorio_session.metadata[0].name
    namespace = kubernetes_namespace.factorio_sessions.metadata[0].name
  }
  role_ref {
    api_group = "rbac.authorization.k8s.io"
    kind      = "Role"
    name      = kubernetes_role.factorio_session.metadata[0].name
  }
}

resource "kubernetes_daemonset" "image_puller" {
  metadata {
    name      = "image-puller"
    namespace = kubernetes_namespace.insta_factorio.metadata[0].name
  }
  spec {
    selector {
      match_labels = { app = "image-puller" }
    }
    template {
      metadata {
        labels = { app = "image-puller" }
      }
      spec {
        node_selector = { role = "sessions" }
        init_container {
          name              = "pull-factorio"
          image             = "${data.terraform_remote_state.persistent.outputs.ecr_factorio_url}:latest"
          image_pull_policy = "Always"
          command           = ["sh", "-c", "echo pulled"]
        }
        container {
          name    = "pause"
          image   = "${data.terraform_remote_state.persistent.outputs.ecr_factorio_url}:latest"
          command = ["sleep", "infinity"]
        }
      }
    }
  }
}

resource "kubernetes_secret" "database_url" {
  metadata {
    name      = "insta-factorio-db"
    namespace = kubernetes_namespace.insta_factorio.metadata[0].name
  }
  data = {
    DATABASE_URL = data.terraform_remote_state.persistent.outputs.database_url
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
        node_selector        = { role = "server" }
        container {
          name  = "server"
          image = "${data.terraform_remote_state.persistent.outputs.ecr_server_url}:latest"
          port {
            container_port = 8080
          }
          env {
            name  = "GATEWAY_URL"
            value = "http://gateway.insta-factorio-gateway.svc.cluster.local:8081"
          }
          env {
            name  = "SAVES_BUCKET"
            value = data.terraform_remote_state.persistent.outputs.saves_bucket
          }
          env {
            name = "DATABASE_URL"
            value_from {
              secret_key_ref {
                name = kubernetes_secret.database_url.metadata[0].name
                key  = "DATABASE_URL"
              }
            }
          }
          env {
            name  = "COGNITO_CLIENT_ID"
            value = data.terraform_remote_state.persistent.outputs.cognito_client_id
          }
          env {
            name  = "COGNITO_USER_POOL_ID"
            value = data.terraform_remote_state.persistent.outputs.cognito_user_pool_id
          }
          env {
            name  = "CORS_ALLOWED_ORIGINS"
            value = var.cors_allowed_origins
          }
        }
      }
    }
  }
}

resource "kubernetes_service" "insta_factorio" {
  metadata {
    name      = "insta-factorio"
    namespace = kubernetes_namespace.insta_factorio.metadata[0].name
    labels    = { app = "server" }
  }
  spec {
    type     = "LoadBalancer"
    selector = { app = "server" }
    port {
      name        = "http"
      protocol    = "TCP"
      port        = 80
      target_port = 8080
    }
  }
}

resource "null_resource" "service_monitor" {
    triggers = {
      manifest = filesha256("${path.module}/service-monitor.yaml")
    }

    provisioner "local-exec" {
      command = "aws eks update-kubeconfig --name insta-factorio --region us-west-2 --profile terraform && kubectl apply -f ${path.module}/service-monitor.yaml"
    }

    depends_on = [helm_release.prometheus]
}

resource "kubernetes_config_map" "grafana_dashboard_create_session" {
  metadata {
    name      = "grafana-dashboard-create-session"
    namespace = "monitoring"
    labels = {
      grafana_dashboard = "1"
    }
  }
  data = {
    "CreateSession-dashboard.json" = file("${path.module}/dashboards/CreateSession-dashboard.json")
  }
  depends_on = [helm_release.prometheus]
}


resource "kubernetes_namespace" "insta_factorio_gateway" {
  metadata {
    name = "insta-factorio-gateway"
  }

  depends_on = [aws_eks_access_policy_association.terraform_role]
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
            value = data.terraform_remote_state.persistent.outputs.eip_allocation_id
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
          image = "${data.terraform_remote_state.persistent.outputs.ecr_gateway_url}:latest"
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

resource "kubernetes_pod" "rds_proxy" {
  metadata {
    name      = "rds-proxy"
    namespace = kubernetes_namespace.insta_factorio.metadata[0].name
  }
  spec {
    node_selector = { role = "server" }
    container {
      name    = "socat"
      image   = "alpine/socat"
      command = ["socat", "TCP-LISTEN:5432,fork", "TCP:${data.terraform_remote_state.persistent.outputs.db_address}:5432"]
    }
  }
}
