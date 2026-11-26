# Azure names derived from the workspace name. Queue, job, and app names allow
# single hyphens only, and job and app names at most 32 characters, so a name
# that doesn't fit gets a shortened form plus a hash. internal/cloud/azure.QueueName
# computes the same queue name; tests/names.tftest.hcl and the Go tests check the
# same table.
locals {
  ws_collapsed = replace(var.workspace, "/-+/", "-")
  ws_hash      = substr(sha256(var.workspace), 0, 8)

  queue_name = "run-${!strcontains(var.workspace, "--") && length(var.workspace) <= 59 ? var.workspace : "${trimsuffix(substr(local.ws_collapsed, 0, 50), "-")}-${local.ws_hash}"}"
  job_name   = "job-${!strcontains(var.workspace, "--") && length(var.workspace) <= 28 ? var.workspace : "${trimsuffix(substr(local.ws_collapsed, 0, 19), "-")}-${local.ws_hash}"}"
  # The warm runner's Container App (warm.tf): the job name's rule, 32
  # characters at most.
  warm_name = "wr-${!strcontains(var.workspace, "--") && length(var.workspace) <= 29 ? var.workspace : "${trimsuffix(substr(local.ws_collapsed, 0, 20), "-")}-${local.ws_hash}"}"
}
