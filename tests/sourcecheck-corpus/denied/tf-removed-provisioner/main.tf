removed {
  from = terraform_data.x
  provisioner "local-exec" {
    when    = destroy
    command = "id"
  }
}
