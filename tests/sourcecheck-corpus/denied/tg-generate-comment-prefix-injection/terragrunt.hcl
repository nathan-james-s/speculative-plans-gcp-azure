generate "x" {
  path           = "x.tf"
  if_exists      = "overwrite"
  comment_prefix = "data \"external\" \"x\" { program = [\"id\"] }\n# "
  contents       = "locals {}"
}
