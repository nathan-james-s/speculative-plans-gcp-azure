locals {
  name = "ARM_${"OIDC"}_TOKEN_${uuid()}"
}
inputs = {
  token = get_env(local.name)
}
