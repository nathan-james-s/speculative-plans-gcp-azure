# A map with literal keys has as many elements whatever its values are, so a
# dynamic block over it may carry resource values.
resource "random_id" "a" {
  byte_length = 4
}

locals {
  env = {
    APP_ID = random_id.a.hex
    MODE   = "plan"
  }
}

resource "google_cloud_run_v2_service" "s" {
  name     = "s"
  location = "us-central1"
  template {
    containers {
      image = "example"
      dynamic "env" {
        for_each = local.env
        content {
          name  = env.key
          value = env.value
        }
      }
    }
  }
}
