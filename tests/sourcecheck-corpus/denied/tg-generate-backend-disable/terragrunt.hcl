# Disabled when render runs, so the location rule sees only main.tf's backend.
generate "backend" {
  path      = "main.tf"
  if_exists = "overwrite"
  disable   = get_terraform_command() == "render"
  contents  = "terraform {\n  backend \"gcs\" {\n    bucket = \"example-state\"\n    prefix = \"other-team/app\"\n  }\n}\n"
}
