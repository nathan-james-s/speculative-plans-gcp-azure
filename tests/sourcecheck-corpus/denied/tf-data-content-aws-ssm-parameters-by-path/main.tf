data "aws_ssm_parameters_by_path" "x" {
}

output "x" {
  value     = data.aws_ssm_parameters_by_path.x
  sensitive = true
}
