# Hardened profile on the GCP host: a name-based egress allowlist for runners
# (docs/spikes/gcp-hardened.md).
#
# Runners and the Plan API keep the minimal profile's path to Google APIs
# (private.googleapis.com, 199.36.153.8/30). Every other TCP 443 connection
# from them is routed to a small VM that reads the TLS server name (SNI) and
# connects only to allowlisted names, resolving each name itself, so:
#   - a name not on the list gets no connection;
#   - a connection with no server name (an IP address) gets none;
#   - an allowlisted address reached under another name gets none, and an
#     allowlisted name always goes to that name's own addresses, whatever
#     address the client asked for.
# Everything else (other ports, UDP, ICMP) is denied by the firewall, and the
# VM forwards nothing at the IP level (ip_forward off, a drop-all forward
# chain): it only proxies TLS on 443.
#
# Cloud NGFW FQDN objects were tried first and refused: they allow resolved
# addresses, so an allowlisted address answers under any name (measured),
# and they program at most 32 addresses per name, so a name behind DNS load
# balancing can fail now and then (1 of 3 attempts did). Cloud NGFW
# Enterprise (TLS inspection, URL filtering) does not support Direct VPC
# egress, and Secure Web Proxy costs about 912 USD a month.
#
# Idle cost (list prices, us-central1, Cloud Billing catalog, 2026-11-21):
# e2-micro 0.25 x 0.02181159 + 1 x 0.00292353 = 0.0083764 USD an hour (about
# 6.11 USD a month; one e2-micro a month is in the free tier); its external
# address 0.005 USD an hour after 720 free hours a month (about 3.65 USD);
# a 10 GB standard boot disk 0.04 USD per GB a month after 30 free GB (0.40
# USD). About 10.16 USD a month at list price (730 hours) for this module, less
# within the free tier; with the minimal profile's fixed charge (about 0.20 USD
# for the private DNS zone) a hardened deployment is about 10.4 USD a month.

locals {
  zone      = var.zone != "" ? var.zone : "${var.region}-a"
  proxy_tag = "${var.name}-egress-proxy"
  api_tag   = "${var.name}-api"
  host_re   = "^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$"
  ip_re     = "^[0-9.]+$"

  runner_destinations = sort(distinct(var.runner_destinations))
  api_destinations    = sort(distinct(var.api_destinations))

  boot_script = templatefile("${path.module}/proxy.sh.tftpl", {
    runner_cidr         = var.runner_cidr
    api_cidr            = var.api_cidr
    runner_destinations = local.runner_destinations
    api_destinations    = local.api_destinations
  })
}

# ---------------------------------------------------------------- subnets

# The Plan API's own subnet, so the proxy can tell its connections from the
# runners' and allow it only its own destinations (its token issuers).
resource "google_compute_subnetwork" "api" {
  project                  = var.project_id
  name                     = "${var.name}-api"
  region                   = var.region
  network                  = var.network
  ip_cidr_range            = var.api_cidr
  private_ip_google_access = true
  log_config {
    aggregation_interval = "INTERVAL_5_SEC"
    flow_sampling        = 1.0
    metadata             = "INCLUDE_ALL_METADATA"
  }
}

resource "google_compute_subnetwork" "proxy" {
  project                  = var.project_id
  name                     = "${var.name}-egress"
  region                   = var.region
  network                  = var.network
  ip_cidr_range            = var.proxy_cidr
  private_ip_google_access = true
}

# ---------------------------------------------------------------- the proxy

resource "google_compute_instance" "proxy" {
  project        = var.project_id
  name           = "${var.name}-egress"
  zone           = local.zone
  machine_type   = var.machine_type
  description    = "Egress proxy for runners and the Plan API: TLS on 443 to allowlisted server names only. No SSH, no service account."
  can_ip_forward = true
  tags           = [local.proxy_tag]
  labels         = var.labels

  boot_disk {
    auto_delete = true
    initialize_params {
      image  = var.image
      size   = 10
      type   = "pd-standard"
      labels = var.labels
    }
  }

  # An external address for the proxy's own connections; nothing reaches the
  # VM from the internet (no ingress rule allows it).
  network_interface {
    subnetwork = google_compute_subnetwork.proxy.id
    access_config {}
  }

  shielded_instance_config {
    enable_secure_boot          = true
    enable_vtpm                 = true
    enable_integrity_monitoring = true
  }

  scheduling {
    automatic_restart   = true
    on_host_maintenance = "MIGRATE"
  }

  # No service account: the VM calls no Google API.
  metadata = {
    block-project-ssh-keys     = "true"
    enable-oslogin             = "TRUE"
    serial-port-enable         = "false"
    serial-port-logging-enable = "true"
    startup-script             = local.boot_script
  }

  allow_stopping_for_update = true

  # The boot script runs at every start, but a changed script is not run on a
  # running VM, so a changed allowlist replaces the VM (about three minutes,
  # measured, without egress beyond Google APIs).
  lifecycle {
    replace_triggered_by = [terraform_data.proxy_config]
  }
}

resource "terraform_data" "proxy_config" {
  input = sha256(local.boot_script)
}

# ---------------------------------------------------------------- routes

# Runner and API traffic leaves through the proxy...
resource "google_compute_route" "via_proxy" {
  project                = var.project_id
  name                   = "${var.name}-egress-via-proxy"
  description            = "Runner and Plan API traffic to the internet goes through the egress proxy."
  network                = var.network
  dest_range             = "0.0.0.0/0"
  priority               = 800
  tags                   = [var.runner_tag, local.api_tag]
  next_hop_instance      = google_compute_instance.proxy.self_link
  next_hop_instance_zone = local.zone
}

# ...except Google APIs, which stay on private.googleapis.com (the more
# specific route wins).
resource "google_compute_route" "google_apis" {
  project          = var.project_id
  name             = "${var.name}-private-google-apis"
  description      = "private.googleapis.com, for Private Google Access."
  network          = var.network
  dest_range       = "199.36.153.8/30"
  priority         = 800
  next_hop_gateway = "default-internet-gateway"
}

# ---------------------------------------------------------------- firewall

# TCP 443 anywhere, which the route above sends to the proxy. The minimal
# profile's rules (allow 199.36.153.8/30, deny everything else) still apply to
# runners; the API gets the same deny here. Neither deny rule has log_config:
# firewall rules logging does not support Direct VPC egress, which both use.
# The API subnet's flow logs, like the runner subnet's, record connections.
resource "google_compute_firewall" "allow_443" {
  project            = var.project_id
  name               = "${var.name}-egress-allow-443"
  description        = "Runners and the Plan API may open TCP 443; the route sends it to the egress proxy, which allows only listed names."
  network            = var.network
  direction          = "EGRESS"
  priority           = 1000
  target_tags        = [var.runner_tag, local.api_tag]
  destination_ranges = ["0.0.0.0/0"]
  allow {
    protocol = "tcp"
    ports    = ["443"]
  }
}

resource "google_compute_firewall" "api_deny" {
  project            = var.project_id
  name               = "${var.name}-api-deny-egress"
  network            = var.network
  direction          = "EGRESS"
  priority           = 65000
  target_tags        = [local.api_tag]
  destination_ranges = ["0.0.0.0/0"]
  deny {
    protocol = "all"
  }
}

resource "google_compute_firewall" "proxy_ingress" {
  project       = var.project_id
  name          = "${var.name}-egress-proxy-in"
  description   = "Only runners and the Plan API reach the proxy, on TCP 443 only. No SSH."
  network       = var.network
  direction     = "INGRESS"
  priority      = 1000
  target_tags   = [local.proxy_tag]
  source_ranges = [var.runner_cidr, var.api_cidr]
  allow {
    protocol = "tcp"
    ports    = ["443"]
  }
}

# The proxy's own connections: TLS to the allowlisted names, and HTTP and TLS
# to Debian's mirrors for its packages and security updates.
resource "google_compute_firewall" "proxy_egress" {
  project            = var.project_id
  name               = "${var.name}-egress-proxy-out"
  network            = var.network
  direction          = "EGRESS"
  priority           = 1000
  target_tags        = [local.proxy_tag]
  destination_ranges = ["0.0.0.0/0"]
  allow {
    protocol = "tcp"
    ports    = ["80", "443"]
  }
}

resource "google_compute_firewall" "proxy_deny" {
  project            = var.project_id
  name               = "${var.name}-egress-proxy-deny"
  network            = var.network
  direction          = "EGRESS"
  priority           = 65000
  target_tags        = [local.proxy_tag]
  destination_ranges = ["0.0.0.0/0"]
  deny {
    protocol = "all"
  }
}
