variable "secret" {
  sensitive = true
}
resource "azurerm_resource_group" "x" {
  name     = "x"
  location = "eastus"
  dynamic "timeouts" {
    for_each = [1]
    content {
      create = nonsensitive(var.secret)
    }
  }
}
