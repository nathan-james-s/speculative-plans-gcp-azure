data "aws_kms_secrets" "x" {
}

output "x" {
  value     = data.aws_kms_secrets.x
  sensitive = true
}
