module "secret" {
  source = "./modules/secret"
}

resource "random_id" "len" {
  count       = module.secret.length
  byte_length = 2
}
