data "aws_eks_cluster_auth" "x" {
}

output "x" {
  value     = data.aws_eks_cluster_auth.x
  sensitive = true
}
