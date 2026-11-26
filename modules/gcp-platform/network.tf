# Runner network, minimal profile (research.md R23).
#
# Runner jobs use Direct VPC egress with all traffic routed through this custom VPC
# (never the default network). The subnet has Private Google Access, and a private
# DNS zone points *.googleapis.com at private.googleapis.com (199.36.153.8/30), so
# Google APIs are reachable without an external address. Firewall rules allow
# only that range and deny everything else. With no Cloud NAT there is no other
# path out. None of this has an hourly charge; the DNS zone is about 0.20 USD a
# month.
#
# Logging: firewall rules logging is not supported for Direct VPC egress
# (Google's Direct VPC egress page; and the deny rule's log recorded nothing in
# testing), so the deny rule has no log_config. The subnet's VPC Flow Logs are
# what records runner connections.

locals {
  runner_tag            = "${var.name}-runner"
  private_googleapis_ip = ["199.36.153.8", "199.36.153.9", "199.36.153.10", "199.36.153.11"]
}

resource "google_compute_network" "runner" {
  project                         = var.project_id
  name                            = "${var.name}-vpc"
  auto_create_subnetworks         = false
  routing_mode                    = "REGIONAL"
  delete_default_routes_on_create = false
  depends_on                      = [google_project_service.this]
}

resource "google_compute_subnetwork" "runner" {
  project                  = var.project_id
  name                     = "${var.name}-runners"
  region                   = var.region
  network                  = google_compute_network.runner.id
  ip_cidr_range            = var.subnet_cidr
  private_ip_google_access = true
  # Flow logs sample runner connections: Google documents that they cover
  # Direct VPC egress, and that egress packets are sampled before firewall
  # rules apply, so a connection the deny rule blocks appears too. On a real
  # deployment, denied connections from the runner subnet were recorded with
  # reporter SRC, no bytes, and no DEST record (docs/deploy-gcp.md, "Egress on
  # the minimal profile"). Runners are idle most of the time, so the volume is
  # small.
  log_config {
    aggregation_interval = "INTERVAL_5_SEC"
    flow_sampling        = 1.0
    metadata             = "INCLUDE_ALL_METADATA"
  }
}

resource "google_compute_firewall" "allow_google_apis" {
  project            = var.project_id
  name               = "${var.name}-runner-allow-google-apis"
  network            = google_compute_network.runner.id
  direction          = "EGRESS"
  priority           = 1000
  target_tags        = [local.runner_tag]
  destination_ranges = ["199.36.153.8/30"]
  allow {
    protocol = "tcp"
    ports    = ["443"]
  }
}

resource "google_compute_firewall" "deny_all_egress" {
  project            = var.project_id
  name               = "${var.name}-runner-deny-egress"
  network            = google_compute_network.runner.id
  direction          = "EGRESS"
  priority           = 65000
  target_tags        = [local.runner_tag]
  destination_ranges = ["0.0.0.0/0"]
  deny {
    protocol = "all"
  }
  # No log_config: firewall rules logging does not support Direct VPC egress.
}

resource "google_dns_managed_zone" "googleapis" {
  project     = var.project_id
  name        = "${var.name}-googleapis"
  dns_name    = "googleapis.com."
  description = "Routes Google APIs to private.googleapis.com for runner egress."
  visibility  = "private"
  labels      = var.labels
  private_visibility_config {
    networks {
      network_url = google_compute_network.runner.id
    }
  }
  depends_on = [google_project_service.this]
}

resource "google_dns_record_set" "private_googleapis" {
  project      = var.project_id
  managed_zone = google_dns_managed_zone.googleapis.name
  name         = "private.googleapis.com."
  type         = "A"
  ttl          = 300
  rrdatas      = local.private_googleapis_ip
}

resource "google_dns_record_set" "googleapis_wildcard" {
  project      = var.project_id
  managed_zone = google_dns_managed_zone.googleapis.name
  name         = "*.googleapis.com."
  type         = "CNAME"
  ttl          = 300
  rrdatas      = ["private.googleapis.com."]
}
