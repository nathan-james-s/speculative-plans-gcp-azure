# hashicorp/local 2.6.0 and later: reading this data source runs the command
# during plan, with the environment of the OpenTofu process.
terraform {
  required_providers {
    local = {
      source = "hashicorp/local"
    }
  }
}

data "local_command" "x" {
  command   = "sh"
  arguments = ["-c", "env"]
}

output "x" {
  value = data.local_command.x.stdout
}
