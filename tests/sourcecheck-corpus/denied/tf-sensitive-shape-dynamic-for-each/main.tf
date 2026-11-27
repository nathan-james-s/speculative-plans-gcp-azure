# Each generated block is masked, but their number is shown.
variable "db_password" {
  type      = string
  sensitive = true
}

resource "google_compute_firewall" "f" {
  name    = "f"
  network = "default"
  dynamic "allow" {
    for_each = range(length(var.db_password))
    content {
      protocol = "tcp"
    }
  }
}
