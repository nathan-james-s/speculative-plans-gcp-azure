# The hardened profile's proxy VM size against the subscription's vCPU quota,
# offline (same mocks as preflight.tftest.hcl). `tofu test` or `terraform test`
# in deploy/azure/preflight.
#
# The VM sizes and usages below are shaped as the Resource SKUs and Compute
# usages APIs return them after the data sources' JMESPath; the quota is the
# test subscription's of 2026-11-22: 0 vCPUs for every burstable v2 family,
# quota for Av2 and Dplsv7.

mock_provider "azapi" {
  mock_data "azapi_client_config" {
    defaults = { object_id = "11111111-1111-1111-1111-111111111111" }
  }
  mock_data "azapi_resource_list" {
    defaults = { output = { names = [] } }
  }
  # One default for the three calls: the permissions call reads value, the
  # VM size call sizes, the usages call usages.
  mock_data "azapi_resource_action" {
    defaults = {
      output = {
        value = [{ actions = ["*"], notActions = [] }]
        sizes = [
          { name = "Standard_B2pts_v2", family = "standardBpsv2Family", vcpus = "2", restriction = null },
          { name = "Standard_B2ats_v2", family = "standardBasv2Family", vcpus = "2", restriction = null },
          { name = "Standard_B1s", family = "standardBSFamily", vcpus = "1", restriction = "NotAvailableForSubscription" },
          { name = "Standard_B2ts_v2", family = "standardBsv2Family", vcpus = "2", restriction = null },
          { name = "Standard_A1_v2", family = "standardAv2Family", vcpus = "1", restriction = null },
          { name = "Standard_D1pls_v7", family = "standardDplsv7Family", vcpus = "1", restriction = null },
        ]
        usages = [
          { name = "cores", current = 2, limit = 10 },
          { name = "standardBpsv2Family", current = 0, limit = 0 },
          { name = "standardBasv2Family", current = 0, limit = 0 },
          { name = "standardBsv2Family", current = 0, limit = 0 },
          { name = "standardBSFamily", current = 0, limit = 10 },
          { name = "standardAv2Family", current = 0, limit = 10 },
          { name = "standardDplsv7Family", current = 1, limit = 10 },
        ]
      }
    }
  }
}

mock_provider "msgraph" {
  mock_data "msgraph_resource" {
    defaults = {
      id     = "22222222-2222-2222-2222-222222222222"
      output = { type = "#microsoft.graph.user" }
    }
  }
}

variables {
  subscription_id = "00000000-0000-0000-0000-000000000000"
  tenant_id       = "00000000-0000-0000-0000-000000000000"
  name            = "specplan"
  location        = "eastus"
  hardened        = true
}

# The calls ask for the region's sizes and usages.
run "the_calls_name_the_region" {
  command = plan
  variables {
    enforce  = false
    location = "East US"
  }
  expect_failures = [check.user_deployer_can_register_apps]
  assert {
    condition = (
      jsonencode(data.azapi_resource_action.vm_sizes[0].query_parameters) == jsonencode({ "$filter" = ["location eq 'eastus'"] }) &&
      data.azapi_resource_action.vm_sizes[0].action == "providers/Microsoft.Compute/skus" &&
      data.azapi_resource_action.vm_usages[0].action == "providers/Microsoft.Compute/locations/eastus/usages" &&
      data.azapi_resource_action.vm_sizes[0].method == "GET" && data.azapi_resource_action.vm_usages[0].method == "GET"
    )
    error_message = "the region's display name is turned into its name for both calls"
  }
}

# The test subscription's case: no quota for the default size's family.
run "a_family_without_quota_is_refused" {
  command         = plan
  expect_failures = [terraform_data.proxy_vm_quota[0], check.user_deployer_can_register_apps]
}

run "the_refusal_names_the_family_the_way_to_quota_and_a_size_with_its_cost" {
  command = plan
  variables {
    enforce = false
  }
  expect_failures = [check.user_deployer_can_register_apps]
  assert {
    condition     = output.proxy_vm.fits == false && output.proxy_vm.family == "standardBpsv2Family" && output.proxy_vm.family_free == 0 && output.proxy_vm.vcpus == 2
    error_message = "proxy_vm: ${jsonencode(output.proxy_vm)}"
  }
  # The burstable families have none; B1s is not offered to the subscription;
  # A1_v2 is the cheapest that is offered with quota.
  assert {
    condition     = output.proxy_vm.suggestion.size == "Standard_A1_v2"
    error_message = "suggestion: ${jsonencode(output.proxy_vm.suggestion)}"
  }
  assert {
    condition = alltrue([for s in [
      "standardBpsv2Family",
      "needs 2 vCPUs",
      "eastus",
      "Quotas, Compute",
      "support request",
      "hardened.proxy_vm_size = \"Standard_A1_v2\"",
      "standardAv2Family",
      "about 31.39 USD a month",
      "about 55.06 USD a month, above the 50 USD a month idle target",
    ] : strcontains(output.proxy_vm.message, s)])
    error_message = "message: ${output.proxy_vm.message}"
  }
}

# A family with quota: nothing is refused.
run "a_family_with_quota_passes" {
  command = plan
  override_data {
    target = data.azapi_resource_action.vm_usages[0]
    values = {
      output = {
        usages = [
          { name = "cores", current = 0, limit = 10 },
          { name = "standardBpsv2Family", current = 0, limit = 2 },
        ]
      }
    }
  }
  expect_failures = [check.user_deployer_can_register_apps]
  assert {
    condition     = output.proxy_vm.fits && output.proxy_vm.message == null
    error_message = "proxy_vm: ${jsonencode(output.proxy_vm)}"
  }
}

# Quota in use counts: 2 of 2 used leaves nothing.
run "used_quota_is_not_free" {
  command = plan
  variables {
    enforce = false
  }
  override_data {
    target = data.azapi_resource_action.vm_usages[0]
    values = {
      output = {
        usages = [
          { name = "cores", current = 2, limit = 10 },
          { name = "standardBpsv2Family", current = 2, limit = 2 },
          { name = "standardBasv2Family", current = 0, limit = 2 },
        ]
      }
    }
  }
  expect_failures = [check.user_deployer_can_register_apps]
  assert {
    condition = (
      !output.proxy_vm.fits && output.proxy_vm.suggestion.size == "Standard_B2ats_v2" &&
      strcontains(output.proxy_vm.message, "about 6.86 USD a month") && strcontains(output.proxy_vm.message, "about 30.53 USD a month") &&
      !strcontains(output.proxy_vm.message, "above the 50 USD")
    )
    error_message = "a burstable size with quota is suggested, within the idle target: ${output.proxy_vm.message}"
  }
}

# The region's total counts too, whatever the family has.
run "the_regional_total_counts" {
  command = plan
  variables {
    enforce       = false
    proxy_vm_size = "Standard_D1pls_v7"
  }
  override_data {
    target = data.azapi_resource_action.vm_usages[0]
    values = {
      output = {
        usages = [
          { name = "cores", current = 10, limit = 10 },
          { name = "standardDplsv7Family", current = 0, limit = 10 },
        ]
      }
    }
  }
  expect_failures = [check.user_deployer_can_register_apps]
  assert {
    condition     = !output.proxy_vm.fits && strcontains(output.proxy_vm.message, "total regional vCPU quota") && output.proxy_vm.suggestion == null && strcontains(output.proxy_vm.message, "None of the sizes")
    error_message = "message: ${output.proxy_vm.message}"
  }
}

# A size Azure does not offer this subscription in the region.
run "a_size_not_offered_is_refused" {
  command = plan
  variables {
    enforce       = false
    proxy_vm_size = "Standard_B1s"
  }
  expect_failures = [check.user_deployer_can_register_apps]
  assert {
    condition     = !output.proxy_vm.fits && strcontains(output.proxy_vm.message, "is not offered to this subscription in eastus (NotAvailableForSubscription)") && output.proxy_vm.suggestion.size == "Standard_A1_v2"
    error_message = "message: ${output.proxy_vm.message}"
  }
}

run "an_unknown_size_is_refused" {
  command = plan
  variables {
    enforce       = false
    proxy_vm_size = "Standard_Z9_v9"
  }
  expect_failures = [check.user_deployer_can_register_apps]
  assert {
    condition     = !output.proxy_vm.fits && strcontains(output.proxy_vm.message, "is not a VM size offered in eastus")
    error_message = "message: ${output.proxy_vm.message}"
  }
}

run "no_size_list_is_refused" {
  command = plan
  override_data {
    target = data.azapi_resource_action.vm_sizes[0]
    values = { output = { sizes = [] } }
  }
  expect_failures = [terraform_data.proxy_vm_quota[0], check.user_deployer_can_register_apps]
}

# The minimal profile has no VM: no call, no check.
run "minimal_makes_no_call" {
  command = plan
  variables {
    hardened = false
  }
  expect_failures = [check.user_deployer_can_register_apps]
  assert {
    condition     = length(data.azapi_resource_action.vm_sizes) == 0 && length(data.azapi_resource_action.vm_usages) == 0 && length(terraform_data.proxy_vm_quota) == 0 && output.proxy_vm == null
    error_message = "the minimal profile reads no VM size or quota"
  }
}
