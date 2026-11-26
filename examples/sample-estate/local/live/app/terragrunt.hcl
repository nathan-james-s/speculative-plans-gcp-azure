# A Terragrunt unit whose backend is declared in main.tf; live/new beside it is
# a plain OpenTofu root. `iac plan --all live` plans both kinds in one run.
inputs = {}
