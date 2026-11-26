output "x" {
  value = provider::terraform::decode_tfvars("a = 1")
}
