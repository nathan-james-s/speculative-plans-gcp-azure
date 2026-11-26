data "aws_s3_object" "x" {
}

output "x" {
  value     = data.aws_s3_object.x
  sensitive = true
}
