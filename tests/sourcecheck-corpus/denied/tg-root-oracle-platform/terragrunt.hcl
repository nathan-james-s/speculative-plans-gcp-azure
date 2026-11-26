# Functions the check does not evaluate are unknown, so both arms are checked.
inputs = {
  region = get_env(get_platform() == "linux" ? "ARM_CLIENT_SECRET" : "DEPLOY_REGION")
}
