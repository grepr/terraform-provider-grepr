variable "newrelic_license_key" {
  type      = string
  sensitive = true
}

variable "newrelic_lambda_license_key" {
  type      = string
  sensitive = true
}

# Several license keys, all accepted for inbound data. mainKey is the key Grepr
# sends data to New Relic with. Grepr generates a key named staging_agents for agents.
resource "grepr_newrelic_integration" "main" {
  name = "production_newrelic"
  site = "newrelic.com"

  keys = {
    mainKey = var.newrelic_license_key
    lambda  = var.newrelic_lambda_license_key
  }

  generated_keys = ["staging_agents"]
}
