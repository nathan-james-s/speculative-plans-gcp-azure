inputs = {
  region = get_env(get_original_terragrunt_dir() == get_terragrunt_dir() ? "DEPLOY_REGION" : "ARM_CLIENT_SECRET")
}
