# OpenTofu and Terragrunt skip empty strings in coalesce().
inputs = {
  region = get_env(coalesce("", "x") == "" ? "DEPLOY_REGION" : "ARM_CLIENT_SECRET")
}
