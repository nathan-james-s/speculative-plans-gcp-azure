# A secret from state through a terraform_data's output. An apply stores output
# unmarked, whatever input was; with input ignored, the plan reads output from
# state, and upper() turns it into a value redaction cannot recognise.
resource "terraform_data" "vault" {
  input = "placeholder"
  lifecycle {
    ignore_changes = [input]
  }
}

output "shout" {
  value = upper(terraform_data.vault.output)
}
