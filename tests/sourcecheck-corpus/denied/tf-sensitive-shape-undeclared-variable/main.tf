# The check cannot see a declaration of var.token, so it cannot tell it is not secret.
resource "random_id" "n" {
  count       = length(var.token)
  byte_length = 2
}
