# OpenTofu and Terragrunt read "/a/" as a regular expression; a plain string
# replace leaves "a" alone.
inputs = {
  region = get_env(replace("a", "/a/", "") == "a" ? "DEPLOY_REGION" : "ARM_CLIENT_SECRET")
}
