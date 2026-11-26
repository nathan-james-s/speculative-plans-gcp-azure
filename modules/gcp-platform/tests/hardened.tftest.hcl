# The hardened profile's hooks in modules/gcp-platform (set by deploy/gcp from
# modules/gcp-hardened), offline with mocked providers. On the minimal profile
# they must add nothing.

mock_provider "google" {
  mock_data "google_project" {
    defaults = { number = "123456789012" }
  }
  mock_resource "google_service_account" {
    defaults = {
      email  = "specplan-api@example-project.iam.gserviceaccount.com"
      member = "serviceAccount:specplan-api@example-project.iam.gserviceaccount.com"
    }
  }
  mock_resource "google_compute_network" {
    defaults = { id = "projects/example-project/global/networks/specplan-vpc" }
  }
}

mock_provider "random" {}
mock_provider "time" {}

variables {
  project_id = "example-project"
  region     = "us-central1"
  name       = "specplan"
  profile    = "minimal"
  labels     = { app = "specplan", managed-by = "terraform" }
  images = {
    planapi = "us-central1-docker.pkg.dev/example-project/r/planapi@sha256:1111111111111111111111111111111111111111111111111111111111111111"
    runner  = "us-central1-docker.pkg.dev/example-project/r/runner@sha256:2222222222222222222222222222222222222222222222222222222222222222"
  }
  admins  = []
  issuers = [{ issuer = "https://accounts.google.com", audiences = ["x"], kind = "google" }]
  catalog = { providers = [], module_sources = [], data_http_hosts = [], env_allowlist = [], egress_destinations = [] }
  rate_limits = {
    requests_per_minute                  = 120
    max_concurrent_runs                  = 10
    service_max_concurrent_per_workspace = 3
  }
  retention         = { output_days = 30, audit_days = 365 }
  api_max_instances = 5
}

run "minimal_adds_no_network_controls" {
  command = plan
  assert {
    condition     = length(google_cloud_run_v2_service.api.template[0].vpc_access) == 0
    error_message = "on minimal the API does not use the VPC (it reaches its token issuers directly)"
  }
  assert {
    condition     = length(google_storage_bucket.platform.ip_filter) == 0
    error_message = "on minimal the platform bucket has no IP filter"
  }
  assert {
    condition     = output.network.runner_cidr == "10.8.0.0/24" && output.network.runner_tag == "specplan-runner"
    error_message = "the network output carries what modules/gcp-hardened needs"
  }
}

run "hardened_api_sends_all_traffic_into_the_network" {
  command = plan
  variables {
    profile = "hardened"
    hardened = {
      api_network_interface = {
        network    = "projects/example-project/global/networks/specplan-vpc"
        subnetwork = "projects/example-project/regions/us-central1/subnetworks/specplan-api"
        tags       = ["specplan-api"]
      }
    }
  }
  assert {
    condition = (
      google_cloud_run_v2_service.api.template[0].vpc_access[0].egress == "ALL_TRAFFIC" &&
      google_cloud_run_v2_service.api.template[0].vpc_access[0].network_interfaces[0].subnetwork == "projects/example-project/regions/us-central1/subnetworks/specplan-api" &&
      google_cloud_run_v2_service.api.template[0].vpc_access[0].network_interfaces[0].tags == tolist(["specplan-api"])
    )
    error_message = "all of the API's traffic goes through its own subnet, tagged for the egress proxy's route"
  }
  assert {
    condition     = length(google_storage_bucket.platform.ip_filter) == 0
    error_message = "without storage_ip_filter the bucket is not filtered"
  }
  assert {
    condition     = output.api_settings.SPECPLAN_PROFILE == "hardened" && output.workspace_inputs.profile == "hardened"
    error_message = "the API and the runners are told the profile"
  }
}

run "hardened_bucket_accepts_only_the_platform_network" {
  command = plan
  variables {
    profile = "hardened"
    hardened = {
      api_network_interface = {
        network    = "projects/example-project/global/networks/specplan-vpc"
        subnetwork = "projects/example-project/regions/us-central1/subnetworks/specplan-api"
        tags       = ["specplan-api"]
      }
      storage_ip_filter = {
        vpc_ranges   = ["10.8.1.0/26"]
        public_cidrs = ["203.0.113.7/32"]
      }
    }
  }
  assert {
    condition = (
      google_storage_bucket.platform.ip_filter[0].mode == "Enabled" &&
      google_storage_bucket.platform.ip_filter[0].allow_all_service_agent_access == false &&
      google_storage_bucket.platform.ip_filter[0].allow_cross_org_vpcs == false
    )
    error_message = "the filter is on, with no exemption for service agents or other organizations' networks"
  }
  assert {
    condition     = toset(google_storage_bucket.platform.ip_filter[0].vpc_network_sources[0].allowed_ip_cidr_ranges) == toset(["10.8.0.0/24", "10.8.1.0/26"])
    error_message = "from the platform's network, only the runner and API subnets"
  }
  assert {
    condition     = google_storage_bucket.platform.ip_filter[0].public_network_source[0].allowed_ip_cidr_ranges == tolist(["203.0.113.7/32"])
    error_message = "from the internet, only the listed ranges"
  }
}
