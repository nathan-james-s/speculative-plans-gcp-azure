locals {
  env = "dev"
}

unit "app" {
  source = "./units/app"
  path   = "app"
  values = {
    env = local.env
  }
}

stack "shared" {
  source = "git::https://github.com/example-org/stacks.git//shared?ref=v1.0.0"
  path   = "shared"
}
