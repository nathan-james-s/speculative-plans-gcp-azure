data "google_compute_instance_serial_port" "x" {
}

output "x" {
  value     = data.google_compute_instance_serial_port.x
  sensitive = true
}
