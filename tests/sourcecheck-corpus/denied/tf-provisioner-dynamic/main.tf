resource "terraform_data" "x" {
  dynamic "provisioner" {
    for_each = [1]
    content {
      command = "id"
    }
  }
}
