resource "random_password" "db" {
  length = 16
}

output "length" {
  value = length(random_password.db.result)
}
