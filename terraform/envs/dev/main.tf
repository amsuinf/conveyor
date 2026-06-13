terraform {
  required_version = ">= 1.5.0"
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 5.0" }
  }

  # backend "s3" {
  #   bucket = "your-tfstate-bucket"
  #   key    = "conveyor/dev/terraform.tfstate"
  #   region = "us-east-1"
  #   dynamodb_table = "terraform-locks"
  #   encrypt = true
  # }
}

provider "aws" {
  region = var.region
}

variable "region" {
  type    = string
  default = "us-east-1"
}

# Dev is deliberately small and cheap — single small node group, micro DB.
module "conveyor" {
  source = "../../modules/data-plane"

  name        = "conveyor"
  environment = "dev"
  region      = var.region

  node_instance_types = ["t3.small"]
  node_min_size       = 1
  node_max_size       = 3
  node_desired_size   = 2
  db_instance_class   = "db.t3.micro"
}

output "configure_kubectl" {
  value = module.conveyor.configure_kubectl
}
