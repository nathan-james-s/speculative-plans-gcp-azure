dependency "x" {
  config_path  = "../x"
  mock_outputs = { p = "a.txt" }
}
inputs = {
  creds = file(dependency.x.outputs.p)
}
