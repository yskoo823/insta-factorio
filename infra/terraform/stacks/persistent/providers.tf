terraform {
  required_version = ">= 1.5"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }

  # bucket is provided via -backend-config=backend.hcl (see backend.hcl.example)
  backend "s3" {
    key          = "persistent/terraform.tfstate"
    region       = "us-west-2"
    use_lockfile = true
    encrypt      = true
    profile      = "terraform"
  }
}

provider "aws" {
  region  = var.region
  profile = "terraform"
}
