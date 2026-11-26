# subnet_id is the ID OpenTofu gave terraform_data.subnet when the stand-in
# apply identity applied this unit. It is random and recorded only in this unit's
# state, so a plan of payments-dev/api that shows it has read that state.
resource "terraform_data" "subnet" {
  input = "10.20.0.0/24"
}

output "subnet_id" {
  value = terraform_data.subnet.id
}
