provider "google" {
  project = "p"
  dynamic "external_credentials" {
    for_each = [1]
    content {
      audience = "x"
    }
  }
}
