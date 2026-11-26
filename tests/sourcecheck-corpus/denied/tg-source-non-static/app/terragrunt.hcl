dependency "m" {
  config_path  = "../m"
  mock_outputs = { src = "./x" }
}
terraform {
  source = dependency.m.outputs.src
}
