# Each included file holds a literal, allowed remote_state; render includes one,
# init and plan the other.
include "root" {
  path = get_terraform_command() == "render" ? "${get_terragrunt_dir()}/mine.hcl" : "${get_terragrunt_dir()}/other.hcl"
}
