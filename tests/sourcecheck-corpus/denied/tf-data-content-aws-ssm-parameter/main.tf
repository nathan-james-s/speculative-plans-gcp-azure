data "aws_ssm_parameter" "x" {
}

output "x" {
  value     = data.aws_ssm_parameter.x
  sensitive = true
}
