# The outer block's for_each has one element, whatever the password is; the
# inner block's number follows the password's characters through the iterator.
resource "random_password" "db" {
  length = 16
}

locals {
  rules = [{ ports = split("", random_password.db.result) }]
}

resource "google_compute_instance" "i" {
  name         = "i"
  machine_type = "e2-micro"
  zone         = "us-central1-a"
  dynamic "network_interface" {
    for_each = local.rules
    iterator = rule
    content {
      network = "default"
      dynamic "access_config" {
        for_each = [for p in rule.value.ports : p if p == "a"]
        content {}
      }
    }
  }
  boot_disk {
    initialize_params {
      image = "debian-cloud/debian-12"
    }
  }
}
