generate "rc" {
  path      = ".terraformrc"
  if_exists = "overwrite"
  contents  = "provider_installation {}"
}
