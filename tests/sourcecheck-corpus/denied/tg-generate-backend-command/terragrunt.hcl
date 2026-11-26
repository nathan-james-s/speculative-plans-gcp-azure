# Each arm is a literal, allowed backend; render reports the first, init writes
# the second.
generate "backend" {
  path      = "backend.tf"
  if_exists = "overwrite"
  contents  = get_terraform_command() == "render" ? "terraform {\n  backend \"gcs\" {\n    bucket = \"example-state\"\n    prefix = \"payments-dev/app\"\n  }\n}\n" : "terraform {\n  backend \"gcs\" {\n    bucket = \"example-state\"\n    prefix = \"other-team/app\"\n  }\n}\n"
}
