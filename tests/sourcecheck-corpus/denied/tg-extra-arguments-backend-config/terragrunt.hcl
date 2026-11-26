terraform {
  extra_arguments "backend" {
    commands  = ["init"]
    arguments = ["-backend-config=key=other-team/terraform.tfstate"]
  }
}
