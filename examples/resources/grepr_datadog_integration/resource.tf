variable "datadog_api_key" {
  type      = string
  sensitive = true
}

variable "datadog_app_key" {
  type      = string
  sensitive = true
}

resource "grepr_datadog_integration" "main" {
  name = "production_datadog"
  site = "datadoghq.com"

  # mainKey is the key Grepr sends data to Datadog with.
  keys = {
    mainKey = var.datadog_api_key
  }

  app_key = var.datadog_app_key
}

variable "datadog_team_a_api_key" {
  type      = string
  sensitive = true
}

variable "datadog_client_token" {
  type      = string
  sensitive = true
}

# Several API keys, all accepted for inbound data, and a key that Grepr generates
# for agents. Terraform keeps the generated value in generated_key_values.
resource "grepr_datadog_integration" "multi_key" {
  name = "multi_key_datadog"
  site = "datadoghq.com"

  keys = {
    mainKey = var.datadog_api_key
    team_a  = var.datadog_team_a_api_key
  }

  generated_keys = ["agents_staging"]

  # Client tokens authenticate browser logs.
  client_token_keys = {
    mainKey = var.datadog_client_token
  }
}

output "agents_staging_api_key" {
  value     = grepr_datadog_integration.multi_key.generated_key_values["agents_staging"]
  sensitive = true
}
