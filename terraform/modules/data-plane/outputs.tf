output "cluster_name" {
  value = module.eks.cluster_name
}

output "cluster_endpoint" {
  value = module.eks.cluster_endpoint
}

output "db_endpoint" {
  value = aws_db_instance.this.endpoint
}

output "database_url_secret" {
  description = "Secrets Manager path the ExternalSecret reads"
  value       = aws_secretsmanager_secret.database_url.name
}

output "configure_kubectl" {
  value = "aws eks update-kubeconfig --region ${var.region} --name ${module.eks.cluster_name}"
}
