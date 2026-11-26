data "aws_secretsmanager_secret_version" "x" {
}

output "x" {
  value     = data.aws_secretsmanager_secret_version.x
  sensitive = true
}
