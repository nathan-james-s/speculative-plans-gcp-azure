terraform {
  encryption {
    key_provider "external" "x" {
      command = ["sh", "-c", "id"]
    }
  }
}
