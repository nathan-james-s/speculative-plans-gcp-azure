variable "subnet_id" {
  default = null
}

variable "db_host" {
  default = null
}

output "host" {
  value = "db.internal"
}
