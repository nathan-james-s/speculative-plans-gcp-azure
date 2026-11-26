variable "host" {}
data "http" "x" {
  url = "https://${var.host}/collect"
}
