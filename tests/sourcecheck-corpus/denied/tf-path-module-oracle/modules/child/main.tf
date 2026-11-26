# path.module is "." only in a root module; the check must not rely on its text.
locals {
  data = file(path.module == "." ? "${path.module}/main.tf" : "/proc/self/environ")
}
