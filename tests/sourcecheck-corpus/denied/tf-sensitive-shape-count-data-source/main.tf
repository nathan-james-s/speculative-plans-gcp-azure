data "google_compute_zones" "z" {}

resource "random_id" "z" {
  count       = length(data.google_compute_zones.z.names)
  byte_length = 2
}
