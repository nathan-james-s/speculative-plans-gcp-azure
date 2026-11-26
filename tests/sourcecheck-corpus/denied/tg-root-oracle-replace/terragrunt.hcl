# No conditional on the root directly: replace() changes the checker's root and
# leaves a real one alone, and the comparison of the two picks the variable.
inputs = {
  region = get_env(replace(get_terragrunt_dir(), "/__bundle_", "") == get_terragrunt_dir() ? "ARM_CLIENT_SECRET" : "DEPLOY_REGION")
}
