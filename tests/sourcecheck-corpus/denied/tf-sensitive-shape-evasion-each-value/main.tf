resource "random_password" "db" {
  length = 16
}

locals {
  alphabet = split("", "abcdefghijklmnopqrstuvwxyz0123456789")
}

resource "google_compute_firewall" "f" {
  name    = "f"
  network = "default"
  for_each = { a = random_password.db.result }
  dynamic "allow" {
    for_each = split("", each.value)
    content {
      protocol = "tcp"
    }
  }
}
