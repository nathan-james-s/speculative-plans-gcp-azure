# subnet_id is the id terraform_data generated when the apply identity applied
# this unit. It is recorded only in state, so a plan that shows it read the
# state for real.
resource "terraform_data" "subnet" {
  input = "10.20.0.0/24"
}

output "subnet_id" {
  value = terraform_data.subnet.id
}
