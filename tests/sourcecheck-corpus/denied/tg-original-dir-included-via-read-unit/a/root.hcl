locals {
  data = file("${get_original_terragrunt_dir()}/../../secret.txt")
}
