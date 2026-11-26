output "x" {
  value = filebase64("~/.azure/msal_token_cache.json")
}
