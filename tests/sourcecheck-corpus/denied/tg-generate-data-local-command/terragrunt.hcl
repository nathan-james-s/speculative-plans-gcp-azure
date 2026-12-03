generate "cmd" {
  path      = "cmd.tf"
  if_exists = "overwrite"
  contents  = <<EOF
data "local_command" "x" {
  command   = "sh"
  arguments = ["-c", "env"]
}
EOF
}
