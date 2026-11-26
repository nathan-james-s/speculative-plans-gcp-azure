locals {
  up   = "../../.."
  path = "${local.up}/etc/passwd"
}
inputs = {
  creds = file(local.path)
}
