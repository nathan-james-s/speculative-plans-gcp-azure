locals {
  bucket = "example-tfstate"
  env    = read_terragrunt_config("env.hcl")
}

remote_state {
  backend = "gcs"
  config = {
    bucket = local.bucket
    prefix = "${local.env.locals.name}/${path_relative_to_include()}"
  }
}
