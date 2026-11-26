generate "o" {
  path      = "main_override.tf"
  if_exists = "overwrite"
  contents  = "locals {}"
}
