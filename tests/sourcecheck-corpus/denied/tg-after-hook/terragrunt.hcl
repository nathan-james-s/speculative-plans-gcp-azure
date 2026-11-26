terraform {
  after_hook "x" {
    commands = ["plan"]
    execute  = ["id"]
  }
}
