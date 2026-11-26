data "aws_ecr_authorization_token" "x" {
}

output "x" {
  value     = data.aws_ecr_authorization_token.x
  sensitive = true
}
