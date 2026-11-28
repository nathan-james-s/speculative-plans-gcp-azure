# A terraform_data's input, id, and triggers_replace keep their sensitivity, and
# references that only name it read no value.
variable "revision" {
  type = string
}

resource "terraform_data" "pin" {
  input = var.revision
  lifecycle {
    ignore_changes = [input]
  }
}

resource "terraform_data" "app" {
  input      = terraform_data.pin.input
  depends_on = [terraform_data.pin]
  lifecycle {
    replace_triggered_by = [terraform_data.pin]
  }
}

output "pinned" {
  value = [terraform_data.pin.id, terraform_data.pin.input, terraform_data.app.triggers_replace]
}
