# The location rule reads the backend of the module render reports; init copies
# the other one.
terraform {
  source = get_terraform_command() == "render" ? "./mine" : "./other"
}
