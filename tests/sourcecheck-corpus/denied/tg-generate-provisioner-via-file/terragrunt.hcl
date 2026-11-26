generate "x" {
  path      = "x.tf"
  if_exists = "overwrite"
  contents  = file("payload.txt")
}
