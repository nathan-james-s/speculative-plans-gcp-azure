# The extra_read_actions rule against tests/corpus.json, which permcheck's Go
# tests also run its copy of the rule against (TestReadActionCorpus). Each
# refused entry is an attempt to get write power or a credential through as a
# "read". Offline; the module has no resources.

run "azure_refuses_every_credential_and_write_action" {
  command = plan
  variables {
    host    = "azure"
    actions = jsondecode(file("tests/corpus.json")).azure.refused
  }
  assert {
    condition     = output.refused == jsondecode(file("tests/corpus.json")).azure.refused
    error_message = "Azure let through: ${jsonencode(output.allowed)}"
  }
}

run "azure_accepts_plain_reads" {
  command = plan
  variables {
    host    = "azure"
    actions = jsondecode(file("tests/corpus.json")).azure.allowed
  }
  assert {
    condition     = length(output.refused) == 0
    error_message = "Azure refused reads: ${jsonencode(output.refused)}"
  }
}

run "gcp_refuses_every_credential_data_and_write_permission" {
  command = plan
  variables {
    host    = "gcp"
    actions = jsondecode(file("tests/corpus.json")).gcp.refused
  }
  assert {
    condition     = output.refused == jsondecode(file("tests/corpus.json")).gcp.refused
    error_message = "GCP let through: ${jsonencode(output.allowed)}"
  }
}

run "gcp_accepts_control_plane_reads" {
  command = plan
  variables {
    host    = "gcp"
    actions = jsondecode(file("tests/corpus.json")).gcp.allowed
  }
  assert {
    condition     = length(output.refused) == 0
    error_message = "GCP refused reads: ${jsonencode(output.refused)}"
  }
}

# The coordinator's named cases, one by one, so a regression names the action.
run "named_azure_actions" {
  command = plan
  variables {
    host = "azure"
    actions = [
      "Microsoft.Storage/storageAccounts/listKeys/action",
      "Microsoft.Storage/storageAccounts/listAccountSas/action",
      "Microsoft.Storage/storageAccounts/listServiceSas/action",
    ]
  }
  assert {
    condition     = length(output.allowed) == 0
    error_message = "let through: ${jsonencode(output.allowed)}"
  }
}

run "named_gcp_permissions" {
  command = plan
  variables {
    host = "gcp"
    actions = [
      "iam.serviceAccounts.getAccessToken",
      "iam.serviceAccounts.signBlob",
      "secretmanager.versions.access",
      "secretmanager.versions.add",
      "compute.instances.setMetadata",
      "run.jobs.run",
    ]
  }
  assert {
    condition     = length(output.allowed) == 0
    error_message = "let through: ${jsonencode(output.allowed)}"
  }
}

run "a_host_outside_the_two_is_refused" {
  command = plan
  variables {
    host = "aws"
  }
  expect_failures = [var.host]
}
