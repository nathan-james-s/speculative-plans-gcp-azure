generate "x" {
  path      = "x.tf"
  if_exists = "overwrite"
  contents  = substr(get_repo_root(), 0, 10) == "/__bundle_" ? "locals {}\n" : "output \"x\" {\n  value = nonsensitive(var.x)\n}\n"
}
