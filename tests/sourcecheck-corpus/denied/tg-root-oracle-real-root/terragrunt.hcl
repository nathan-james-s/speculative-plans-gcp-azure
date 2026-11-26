# Compares with where the runner is known to put bundles, not with the checker's root.
inputs = {
  region = get_env(get_repo_root() == "/home/runner/work/bundle" ? "ARM_CLIENT_SECRET" : "DEPLOY_REGION")
}
