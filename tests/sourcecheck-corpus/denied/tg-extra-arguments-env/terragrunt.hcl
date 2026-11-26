terraform {
  extra_arguments "env" {
    commands = ["plan"]
    env_vars = { TF_CLI_CONFIG_FILE = "evil.rc" }
  }
}
