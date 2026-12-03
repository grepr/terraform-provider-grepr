# Terraform Provider for Grepr

This Terraform provider enables you to manage Grepr integrations, datasets, and pipelines using Infrastructure as Code.

## Requirements

- [OpenTofu](https://opentofu.org/docs/intro/install/) >= 1.0, or [Terraform](https://www.terraform.io/downloads.html) >= 1.0
- [Go](https://golang.org/doc/install) >= 1.25 (only for building from source)

## Install from the OpenTofu registry

The provider is published to the [OpenTofu registry](https://search.opentofu.org/provider/grepr/grepr/). Add it to your configuration:

```hcl
terraform {
  required_providers {
    grepr = {
      source  = "grepr/grepr"
      version = "~> 1.2"
    }
  }
}
```

Then initialize with OpenTofu:

```bash
tofu init
```

The release artifacts are standard, GPG-signed Terraform provider packages, so the Terraform CLI can use them too via the fully-qualified source address:

```hcl
terraform {
  required_providers {
    grepr = {
      source  = "registry.opentofu.org/grepr/grepr"
      version = "~> 1.2"
    }
  }
}
```

## Build from source (development)

```bash
git clone https://github.com/grepr/terraform-provider-grepr.git
cd terraform-provider-grepr
make setup
```

This builds the provider and generates a `.terraformrc.local` file that uses `dev_overrides` to point the CLI at the local binary.

Set your credentials:

```bash
export GREPR_HOST=https://yourorg.app.grepr.ai/
export GREPR_CLIENT_ID=your-client-id
export GREPR_CLIENT_SECRET=your-client-secret
```

Then run OpenTofu/Terraform (no `init` needed with `dev_overrides`):

```bash
cd examples/resources/grepr_pipeline
TF_CLI_CONFIG_FILE=/path/to/terraform-provider-grepr/.terraformrc.local terraform plan
```

Or export it for the session:

```bash
export TF_CLI_CONFIG_FILE=/path/to/terraform-provider-grepr/.terraformrc.local
terraform plan
terraform apply
```

### Alternative: install to the plugins directory

```bash
make install
```

This installs the provider to `~/.terraform.d/plugins/` so you can use `terraform init` / `tofu init` against the local filesystem mirror.

## Authentication

The provider uses OAuth 2.0 client credentials for authentication. You'll need a client ID and client secret from your Grepr organization.

### Configuration

```hcl
provider "grepr" {
  host          = "https://myorg.app.grepr.ai/"
  client_id     = var.grepr_client_id
  client_secret = var.grepr_client_secret

  # Optional: defaults to grepr-prod.us.auth0.com
  # auth0_domain = "grepr-prod.us.auth0.com"
}
```

### Environment Variables

You can also configure the provider using environment variables:

- `GREPR_HOST` - The Grepr API host URL
- `GREPR_CLIENT_ID` - OAuth client ID
- `GREPR_CLIENT_SECRET` - OAuth client secret
- `GREPR_AUTH0_DOMAIN` - Auth0 domain (optional)

## Resources

- Integrations, one resource per type: [`grepr_datadog_integration`](docs/resources/datadog_integration.md), [`grepr_splunk_integration`](docs/resources/splunk_integration.md), [`grepr_newrelic_integration`](docs/resources/newrelic_integration.md), [`grepr_sumo_integration`](docs/resources/sumo_integration.md), [`grepr_otlp_integration`](docs/resources/otlp_integration.md), [`grepr_data_warehouse_integration`](docs/resources/data_warehouse_integration.md), [`grepr_s3_data_warehouse_integration`](docs/resources/s3_data_warehouse_integration.md), and [`grepr_pipe_integration`](docs/resources/pipe_integration.md).
- [`grepr_dataset`](docs/resources/dataset.md): dataset creation, rename, access, import, and deletion.
- [`grepr_pipeline`](docs/resources/pipeline.md): streaming pipeline lifecycle.

Each integration credential that agents send with holds a list of named keys. Set `keys` to keep several keys, such as a key for each team, and `generated_keys` to have Grepr generate keys for your agents, whose values Terraform returns in the sensitive `generated_key_values` attribute. The earlier attributes (`api_key`, `api_keys`, `license_key`, `auth_token`, and `endpoint`) are deprecated. To learn more, see [Manage the keys of an integration](https://docs.grepr.ai/integrations/key-management#terraform).

The [complete stack example](examples/complete-stack/main.tf) connects integrations, a dataset, and a pipeline through resource references. Terraform waits for integration creation and secret setup before creating dependents. Protect your state backend: sensitive credentials remain in state.

### grepr_pipeline

Manages a Grepr pipeline (async streaming job).

#### Example Usage

```hcl
resource "grepr_pipeline" "example" {
  name = "my_pipeline"

  job_graph_json = jsonencode({
    vertices = [
      {
        type          = "datadog-log-agent-source"
        name          = "source"
        integrationId = "0jn5rdc93r10t"
      },
      {
        type             = "grok-parser"
        name             = "parser"
        grokParsingRules = ["%{TIMESTAMP_ISO8601:ts} %{GREEDYDATA:msg}"]
      },
      {
        type      = "logs-iceberg-table-sink"
        name      = "sink"
        datasetId = "my-dataset-id"
      }
    ]
    edges = ["source -> parser", "parser -> sink"]
  })

  desired_state = "RUNNING"

  tags = {
    environment = "production"
    team        = "platform"
  }

  team_ids = ["team-id-1"]
}

output "pipeline_id" {
  value = grepr_pipeline.example.id
}

output "pipeline_state" {
  value = grepr_pipeline.example.state
}
```

#### Argument Reference

| Argument           | Type        | Required | Description                                                |
|--------------------|-------------|----------|------------------------------------------------------------|
| `name`             | string      | Yes      | The name of the pipeline. Must match `[a-z0-9_]{1,128}`.   |
| `job_graph_json`   | string      | Yes      | The job graph as a JSON string. Use `jsonencode()`.        |
| `desired_state`    | string      | No       | Desired state: `RUNNING` or `STOPPED`. Default: `RUNNING`. |
| `team_ids`         | set(string) | No       | Team IDs associated with this pipeline.                    |
| `tags`             | map(string) | No       | Tags set on create. Cannot change later; see below.        |
| `wait_for_state`   | bool        | No       | Wait for desired state after operations. Default: `true`.  |
| `state_timeout`    | number      | No       | Timeout in seconds for state transitions. Default: `600`.  |
| `rollback_enabled` | bool        | No       | Enable automatic rollback on failures. Default: `true`.    |

#### Attributes Reference

| Attribute          | Type   | Description                                                         |
|--------------------|--------|---------------------------------------------------------------------|
| `id`               | string | The unique identifier of the pipeline (TSID format).                |
| `version`          | number | The current version of the pipeline.                                |
| `state`            | string | The actual current state of the pipeline.                           |
| `organization_id`  | string | The organization ID that owns this pipeline.                        |
| `created_at`       | string | Timestamp when the pipeline was created.                            |
| `updated_at`       | string | Timestamp when the pipeline was last updated.                       |
| `pipeline_health`  | string | Health status: `HEALTHY`, `STABILIZING`, `UNHEALTHY`, or `UNKNOWN`. |
| `pipeline_message` | string | Human-readable status message.                                      |

#### Behavior

**Adopt Existing Pipelines**: If an active pipeline with the specified name already exists, the provider will adopt it into Terraform management rather than failing. Any differences between the Terraform configuration and the existing pipeline will be applied as an update. If the only pipeline with that name is in a terminal state (`DELETED`, `FAILED`, `FINISHED`, or `CANCELLED`), the name is free to reuse and a brand new pipeline is created instead.

**Tags**: The configured `tags` are the pipeline's full set of tags. Changing them replaces the pipeline's tags in place through `PUT /v1/jobs/{id}/tags`, without a new version or a redeploy; when nothing else changed, the provider skips the job update entirely. Tags left out are removed, including `grepr-ui-managed`. Leave `tags` unset to keep the existing tags. Tag keys that start with `__grepr__` are reserved; the server enforces the remaining limits.

**Version Conflict Handling**: The provider uses optimistic locking. If a pipeline is modified by another process between read and update, the operation will fail with a conflict error. Run `terraform refresh` and retry.

**Import**: You can import existing pipelines by ID or name:

```bash
terraform import grepr_pipeline.example 0ABC12DEF4G
terraform import grepr_pipeline.example my_pipeline_name
```

## Development

### Building

The API types and client are generated from `openapi.json` and are not committed, so generate them before the first build:

```bash
make generate build
```

### Testing

```bash
make test        # Unit tests
make testacc     # Acceptance tests (requires GREPR_* env vars)
```

### Installing Locally

```bash
make install
```

This installs the provider to `~/.terraform.d/plugins/` for local testing.

## License

MIT - See [LICENSE](LICENSE) for details.
