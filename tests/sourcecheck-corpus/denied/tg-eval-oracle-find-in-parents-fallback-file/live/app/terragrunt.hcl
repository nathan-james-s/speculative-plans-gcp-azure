# Nothing in the bundle is named etc/hosts, but Terragrunt does not stop
# searching at the bundle root: it finds /etc/hosts on the machine that runs the
# plan, and the fallback is never used.
inputs = {
  hosts = file(find_in_parent_folders("etc/hosts", "ok.txt"))
}
