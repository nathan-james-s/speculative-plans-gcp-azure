# An override file merged over the checked resource.
resource "random_id" "len" {
  count = length(var.db_password)
}
