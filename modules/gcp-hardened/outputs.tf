output "api_network_interface" {
  description = "Direct VPC egress settings for the Plan API service: its subnet and network tag."
  value = {
    network    = var.network
    subnetwork = google_compute_subnetwork.api.id
    tags       = [local.api_tag]
  }
}

output "api_cidr" {
  description = "Range of the Plan API's subnet."
  value       = google_compute_subnetwork.api.ip_cidr_range
}

output "allowlist" {
  description = "What the egress proxy allows, by source: runner and API destination names (TCP 443, by TLS server name). Google APIs are reached directly through private.googleapis.com."
  value = {
    runner = local.runner_destinations
    api    = local.api_destinations
  }
}

output "proxy" {
  description = "The egress proxy VM: name, zone, and its log filter (one line per connection, in the VM's serial port log)."
  value = {
    name       = google_compute_instance.proxy.name
    zone       = google_compute_instance.proxy.zone
    log_filter = "resource.type=\"gce_instance\" AND logName:\"serialconsole.googleapis.com\" AND textPayload:\"specplan-egress\""
  }
}
