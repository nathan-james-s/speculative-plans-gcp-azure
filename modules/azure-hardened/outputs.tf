output "environment_subnet_id" {
  description = "The subnet for the Container Apps environment. Ready only once the proxy has booted and the subnet's route and network security group are attached, so an environment that uses it never starts without its egress path."
  value       = azurerm_subnet.environment.id
  depends_on = [
    azurerm_subnet_route_table_association.environment,
    azurerm_subnet_network_security_group_association.environment,
    azurerm_subnet_network_security_group_association.proxy,
    time_sleep.proxy_boot,
  ]
}

output "environment_subnet_prefix" {
  description = "Address range of the environment subnet."
  value       = local.env_subnet_prefix
}

output "proxy" {
  description = "The egress proxy: its address and the names it allows."
  value = {
    private_ip    = local.proxy_ip
    vm_id         = azurerm_linux_virtual_machine.proxy.id
    allowed_names = local.allowed_names
  }
}

output "virtual_network_id" {
  value = azurerm_virtual_network.platform.id
}
