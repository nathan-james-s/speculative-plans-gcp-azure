# Optional subscription budget (R33).
resource "azurerm_consumption_budget_subscription" "platform" {
  count           = var.budget == null ? 0 : 1
  name            = "${var.name}-monthly"
  subscription_id = "/subscriptions/${var.subscription_id}"
  amount          = var.budget.monthly_amount
  time_grain      = "Monthly"

  time_period {
    start_date = formatdate("YYYY-MM-01'T'00:00:00Z", plantimestamp())
  }

  notification {
    enabled        = true
    operator       = "GreaterThan"
    threshold      = 80
    threshold_type = "Actual"
    contact_emails = var.budget.alert_emails
  }

  notification {
    enabled        = true
    operator       = "GreaterThan"
    threshold      = 100
    threshold_type = "Forecasted"
    contact_emails = var.budget.alert_emails
  }

  lifecycle {
    ignore_changes = [time_period]
  }
}
