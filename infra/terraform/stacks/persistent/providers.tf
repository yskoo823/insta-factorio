terraform {
  required_version = ">= 1.5"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }

  backend "s3" {
    bucket       = "insta-factorio-terraform-state-ACCOUNT_ID"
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
