data "aws_s3_bucket_object" "x" {
}

output "x" {
  value     = data.aws_s3_bucket_object.x
  sensitive = true
}
