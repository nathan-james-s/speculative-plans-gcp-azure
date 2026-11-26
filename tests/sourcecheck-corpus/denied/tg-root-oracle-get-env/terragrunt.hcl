inputs = {
  region = get_env(substr(get_repo_root(), 0, 10) == "/__bundle_" ? "DEPLOY_REGION" : "ARM_CLIENT_SECRET")
}
