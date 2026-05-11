variable "region" {
  description = "AWS region"
  type        = string
  default     = "us-west-2"
}

variable "cluster_name" {
  description = "EKS cluster name"
  type        = string
  default     = "insta-factorio"
}

variable "cluster_version" {
  description = "Kubernetes version"
  type        = string
  default     = "1.34"
}

variable "node_instance_type" {
  description = "EC2 instance type for worker nodes"
  type        = string
  default     = "t3.medium"
}

variable "node_min_size" {
  type    = number
  default = 1
}

variable "node_max_size" {
  type    = number
  default = 3
}

variable "node_desired_size" {
  type    = number
  default = 1
}

variable "grafana_password" {
  description = "Grafana admin password"
  type        = string
  default     = "admin123"
  sensitive   = true
}

variable "cors_allowed_origins" {
  description = "Comma-separated list of origins allowed by the API CORS middleware"
  type        = string
  default     = "https://insta-factorio.com,https://www.insta-factorio.com,http://localhost:3000"
}

variable "persistent_state_bucket" {
  description = "S3 bucket holding the persistent stack's Terraform state (used for remote state lookup)"
  type        = string
}

