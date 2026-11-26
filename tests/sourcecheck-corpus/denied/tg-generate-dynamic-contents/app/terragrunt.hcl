dependency "x" {
  config_path  = "../x"
  mock_outputs = { code = "locals {}" }
}
generate "x" {
  path      = "x.tf"
  if_exists = "overwrite"
  contents  = dependency.x.outputs.code
}
