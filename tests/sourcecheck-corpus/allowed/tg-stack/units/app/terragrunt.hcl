terraform {
  source = "../../modules//app"
}

inputs = {
  env = values.env
}
