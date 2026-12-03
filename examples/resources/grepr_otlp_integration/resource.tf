variable "otlp_auth_header" {
  type      = string
  sensitive = true
}

# Grepr makes the main ingest token when it creates the integration, and
# generates a token for each name in generated_keys.
resource "grepr_otlp_integration" "main" {
  name     = "production_otlp"
  endpoint = "https://otlp.example.com"
  headers  = [{ name = "X-Team", value = "platform" }]

  secret_headers = {
    Authorization = var.otlp_auth_header
  }

  generated_keys = ["team_a", "team_b"]
}

output "otlp_main_token" {
  value     = grepr_otlp_integration.main.ingestion_token
  sensitive = true
}

output "otlp_team_a_token" {
  value     = grepr_otlp_integration.main.generated_key_values["team_a"]
  sensitive = true
}
