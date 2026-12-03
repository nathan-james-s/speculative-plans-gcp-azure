locals {
  names = ["a", "b"]
}

dependency "net" {
  config_path = "../net"
}

inputs = {
  enabled   = true
  names     = local.names
  subnet_id = dependency.net.outputs.subnet_id
}
