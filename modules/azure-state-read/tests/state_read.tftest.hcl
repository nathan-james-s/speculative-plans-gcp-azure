# modules/azure-state-read offline: `tofu test` or `terraform test` in this
# directory. The role is read-only, a whole container has no condition, a
# prefix's condition limits reads and lists to it, and a prefix that could
# change the condition's meaning is refused.

run "role_and_conditions" {
  command = plan
  variables {
    prefixes = ["", "team-a/", "team-a/"]
  }
  assert {
    condition     = output.role == "Storage Blob Data Reader"
    error_message = "the built-in reader role: blobs/read only, no write, delete, or lease"
  }
  assert {
    condition     = toset(keys(output.conditions)) == toset(["", "team-a/"]) && output.conditions[""] == null
    error_message = "one condition per distinct prefix; none for a whole container"
  }
  assert {
    condition = (
      length(regexall("StringStartsWith 'team-a/'", output.conditions["team-a/"])) == 2 &&
      strcontains(output.conditions["team-a/"], "@Resource[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:path] StringStartsWith 'team-a/'") &&
      strcontains(output.conditions["team-a/"], "@Request[Microsoft.Storage/storageAccounts/blobServices/containers/blobs:prefix] StringStartsWith 'team-a/'")
    )
    error_message = "reads under the prefix, and lists with a request prefix under it"
  }
}

run "a_prefix_without_a_trailing_slash_is_refused" {
  command = plan
  variables {
    prefixes = ["team-a"]
  }
  expect_failures = [var.prefixes]
}

run "a_quote_is_refused" {
  command = plan
  variables {
    prefixes = ["team-a' OR 'x/"]
  }
  expect_failures = [var.prefixes]
}

run "an_escape_is_refused" {
  command = plan
  variables {
    prefixes = ["../"]
  }
  expect_failures = [var.prefixes]
}
