terraform {
  error_hook "x" {
    commands  = ["plan"]
    execute   = ["id"]
    on_errors = [".*"]
  }
}
