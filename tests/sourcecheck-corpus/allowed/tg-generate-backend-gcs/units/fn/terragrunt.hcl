include "root" {
  path = find_in_parent_folders("root.hcl")
}

locals {
  common = yamldecode(file("${get_terragrunt_dir()}/settings.yaml"))
  region = get_env("DEPLOY_REGION", "us-central1")
}

terraform {
  source = "${dirname(find_in_parent_folders("root.hcl"))}/modules//function"
}

inputs = merge(local.common, {
  region = local.region
  config = templatefile("${get_terragrunt_dir()}/config.json.tftpl", { name = "fn" })
})
