variable "sumo_collector_url" {
  type      = string
  sensitive = true
}

# mainKey is the collector URL Grepr sends data to Sumo Logic with. Add more
# collector URLs, or names for Grepr to generate in generated_keys, for other senders.
resource "grepr_sumo_integration" "main" {
  name = "production_sumo"

  keys = {
    mainKey = var.sumo_collector_url
  }
}
