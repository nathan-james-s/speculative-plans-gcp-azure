# modules/gcp-hardened offline, with a mocked provider: `tofu test` or
# `terraform test` in modules/gcp-hardened. They try to find a way around the
# allowlist in what the module asks Google Cloud for; that the proxy enforces it
# needs a real deployment (tests/conformance, docs/spikes/gcp-hardened.md).

mock_provider "google" {}

variables {
  project_id          = "example-project"
  region              = "us-central1"
  name                = "specplan"
  labels              = { app = "specplan", managed-by = "terraform" }
  network             = "projects/example-project/global/networks/specplan-vpc"
  runner_tag          = "specplan-runner"
  runner_cidr         = "10.8.0.0/24"
  runner_destinations = ["login.microsoftonline.com", "registry.example.org", "login.microsoftonline.com"]
  api_destinations    = ["accounts.google.com"]
}

run "proxy_has_no_way_in_and_no_identity" {
  command = plan
  assert {
    condition     = length(google_compute_instance.proxy.service_account) == 0
    error_message = "the proxy runs with no service account: it calls no Google API"
  }
  assert {
    condition     = google_compute_instance.proxy.metadata["block-project-ssh-keys"] == "true" && google_compute_instance.proxy.metadata["serial-port-enable"] == "false"
    error_message = "no project SSH keys and no interactive serial console"
  }
  assert {
    condition = (
      google_compute_firewall.proxy_ingress.direction == "INGRESS" &&
      toset(google_compute_firewall.proxy_ingress.source_ranges) == toset(["10.8.0.0/24", "10.8.1.0/26"]) &&
      length(google_compute_firewall.proxy_ingress.allow) == 1 &&
      one(google_compute_firewall.proxy_ingress.allow).protocol == "tcp" &&
      one(google_compute_firewall.proxy_ingress.allow).ports == tolist(["443"])
    )
    error_message = "only the runner and API subnets reach the proxy, on TCP 443 only (no SSH, nothing from the internet)"
  }
  assert {
    condition     = google_compute_instance.proxy.shielded_instance_config[0].enable_secure_boot && google_compute_instance.proxy.machine_type == "e2-micro"
    error_message = "a shielded e2-micro VM"
  }
  assert {
    condition     = google_compute_instance.proxy.labels["app"] == "specplan"
    error_message = "the proxy is labelled"
  }
}

# FR-056: the VM and its boot disk are the module's only labelled types; the
# README lists the rest, which cannot carry labels.
run "every_labelled_resource_type_carries_the_labels" {
  command = plan
  assert {
    condition     = google_compute_instance.proxy.labels == tomap(var.labels)
    error_message = "google_compute_instance"
  }
  assert {
    condition     = one(one(google_compute_instance.proxy.boot_disk).initialize_params).labels == tomap(var.labels)
    error_message = "the proxy's boot disk"
  }
}

# Debian's image starts sshd. The boot script stops, disables, and masks it
# before it does anything else, and a failure to mask stops the script (set -e,
# no "|| true"), which leaves the proxy closed rather than reachable by SSH.
run "the_proxy_runs_no_ssh_daemon" {
  command = plan
  assert {
    condition = (
      strcontains(local.boot_script, "systemctl disable --now ssh.socket ssh.service") &&
      strcontains(local.boot_script, "\nsystemctl mask ssh.socket ssh.service\n") &&
      strcontains(local.boot_script, "systemctl is-active --quiet ssh.service")
    )
    error_message = "the boot script must stop, disable, and mask ssh.service and ssh.socket, and check that sshd is gone"
  }
  assert {
    condition     = strcontains(local.boot_script, "set -eu") && !strcontains(local.boot_script, "systemctl mask ssh.socket ssh.service ||")
    error_message = "a failure to mask sshd must stop the boot script"
  }
  assert {
    condition     = !strcontains(split("systemctl mask ssh.socket ssh.service", local.boot_script)[0], "apt-get") && !strcontains(split("systemctl mask ssh.socket ssh.service", local.boot_script)[0], "nginx -t")
    error_message = "sshd is masked first, before packages are installed or the proxy starts"
  }
  assert {
    condition     = google_compute_instance.proxy.metadata["startup-script"] == local.boot_script
    error_message = "the VM runs the tested script"
  }
}

run "only_runner_and_api_traffic_is_routed_to_the_proxy" {
  command = plan
  assert {
    condition = (
      google_compute_route.via_proxy.dest_range == "0.0.0.0/0" &&
      toset(google_compute_route.via_proxy.tags) == toset(["specplan-runner", "specplan-api"])
    )
    error_message = "the default route through the proxy applies to runners and the API only, never to the proxy itself"
  }
  assert {
    condition = (
      google_compute_route.google_apis.dest_range == "199.36.153.8/30" &&
      google_compute_route.google_apis.next_hop_gateway == "default-internet-gateway" &&
      google_compute_route.google_apis.priority <= google_compute_route.via_proxy.priority
    )
    error_message = "private.googleapis.com stays on Private Google Access"
  }
  assert {
    condition = (
      one(google_compute_firewall.allow_443.allow).ports == tolist(["443"]) &&
      toset(google_compute_firewall.allow_443.target_tags) == toset(["specplan-runner", "specplan-api"]) &&
      google_compute_firewall.allow_443.priority < google_compute_firewall.api_deny.priority
    )
    error_message = "runners and the API may open TCP 443 (to the proxy) and nothing else"
  }
  assert {
    condition     = one(google_compute_firewall.api_deny.deny).protocol == "all" && google_compute_firewall.api_deny.target_tags == toset(["specplan-api"])
    error_message = "the API's other egress is denied"
  }
  # Firewall rules logging does not support Direct VPC egress: a log_config
  # here would claim logging that never happens. The API subnet's flow logs
  # are what records its connections.
  assert {
    condition     = length(google_compute_firewall.api_deny.log_config) == 0
    error_message = "the API's deny rule must not claim firewall logging, which Direct VPC egress does not support"
  }
  assert {
    condition     = google_compute_subnetwork.api.log_config[0].flow_sampling == 1
    error_message = "the API subnet keeps VPC Flow Logs at full sampling"
  }
}

run "each_source_gets_only_its_own_names" {
  command = plan
  assert {
    condition     = output.allowlist.runner == tolist(["login.microsoftonline.com", "registry.example.org"])
    error_message = "runner names are exact, sorted, and deduplicated"
  }
  assert {
    condition = (
      strcontains(local.boot_script, "\"runner login.microsoftonline.com\" login.microsoftonline.com:443;") &&
      strcontains(local.boot_script, "\"runner registry.example.org\" registry.example.org:443;") &&
      strcontains(local.boot_script, "\"api accounts.google.com\" accounts.google.com:443;")
    )
    error_message = "each name is allowed for its own source only"
  }
  assert {
    condition     = !strcontains(local.boot_script, "\"runner accounts.google.com\"") && !strcontains(local.boot_script, "\"api login.microsoftonline.com\"")
    error_message = "a runner may not use the API's names, nor the API the runners'"
  }
  assert {
    condition     = strcontains(local.boot_script, "default 127.0.0.1:9;") && !strcontains(local.boot_script, "hostnames")
    error_message = "anything not listed (no server name, an unlisted name) goes to a closed port; no wildcard matching"
  }
  assert {
    condition     = strcontains(local.boot_script, "policy drop;") && strcontains(local.boot_script, "net.ipv4.ip_forward=0")
    error_message = "the proxy forwards nothing at the IP level"
  }
  assert {
    condition     = strcontains(local.boot_script, "ip saddr { 10.8.0.0/24, 10.8.1.0/26 } tcp dport 443 redirect to :8443")
    error_message = "only TCP 443 from the two subnets reaches nginx"
  }
  assert {
    condition     = strcontains(local.boot_script, "Unattended-Upgrade \"1\"") && strcontains(local.boot_script, "Automatic-Reboot \"true\"")
    error_message = "the proxy patches itself"
  }
}

run "wildcards_are_refused" {
  command = plan
  variables {
    runner_destinations = ["*.blob.core.windows.net"]
  }
  expect_failures = [var.runner_destinations]
}

run "ip_addresses_are_refused" {
  command = plan
  variables {
    runner_destinations = ["1.1.1.1"]
  }
  expect_failures = [var.runner_destinations]
}

# A name is written into the proxy's configuration: anything but a plain host
# name could change it.
run "configuration_injection_is_refused" {
  command = plan
  variables {
    runner_destinations = ["example.com:443; default 1.1.1.1:443"]
  }
  expect_failures = [var.runner_destinations]
}

run "upper_case_and_ports_are_refused" {
  command = plan
  variables {
    api_destinations = ["Accounts.Google.com", "example.com:8443"]
  }
  expect_failures = [var.api_destinations]
}

run "single_label_names_are_refused" {
  command = plan
  variables {
    runner_destinations = ["localhost"]
  }
  expect_failures = [var.runner_destinations]
}

# A long name once made nginx refuse its configuration (map_hash_bucket_size
# 64), which left the proxy closed after a change of list on a real deployment.
run "the_longest_names_fit_the_proxy_configuration" {
  command = plan
  variables {
    runner_destinations = [
      "${join(".", [for i in range(3) : join("", [for j in range(63) : "a"])])}.${join("", [for j in range(61) : "b"])}",
      "an-account-name-of-24ch.blob.core.windows.net",
    ]
  }
  assert {
    condition     = length(var.runner_destinations[0]) == 253 && strcontains(local.boot_script, "map_hash_bucket_size 512;")
    error_message = "the bucket size fits \"runner \" plus a 253-character name"
  }
}

run "a_changed_allowlist_replaces_the_proxy" {
  command = plan
  assert {
    condition     = terraform_data.proxy_config.input == sha256(local.boot_script)
    error_message = "the VM is replaced when its boot configuration changes, so a new allowlist is never left unapplied"
  }
}
