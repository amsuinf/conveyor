terraform {
  required_version = ">= 1.5.0"
  required_providers {
    aws = { source = "hashicorp/aws", version = "~> 5.0" }
  }

  # backend "s3" {
  #   bucket = "your-tfstate-bucket"
  #   key    = "conveyor/prod/terraform.tfstate"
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

# Prod: bigger nodes, room to scale, and a Multi-AZ database (the module flips
# multi_az on automatically when environment == "prod").
module "conveyor" {
  source = "../../modules/data-plane"

  name        = "conveyor"
  environment = "prod"
  region      = var.region

  node_instance_types = ["t3.large"]
  node_min_size       = 3
  node_max_size       = 10
  node_desired_size   = 4
  db_instance_class   = "db.t3.medium"
}

output "configure_kubectl" {
  value = module.conveyor.configure_kubectl
}
