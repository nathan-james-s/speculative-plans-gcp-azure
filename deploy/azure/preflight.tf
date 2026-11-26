# Preflight (T057): fails at plan time, naming the missing right, before
# anything is created. The checks are in ./preflight; see its main.tf.
module "preflight" {
  source = "./preflight"

  subscription_id = var.subscription_id
  tenant_id       = var.tenant_id
  name            = var.name
  budget_enabled  = var.budget != null
  image_mirror    = var.image_mirror
  agent_id        = var.enable_agent_id
  hardened        = var.profile == "hardened"
  location        = var.location
  proxy_vm_size   = try(var.hardened.proxy_vm_size, "Standard_B2pts_v2")
}
