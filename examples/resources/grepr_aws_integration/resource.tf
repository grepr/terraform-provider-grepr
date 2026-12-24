resource "grepr_aws_integration" "main" {
  name       = "production_aws"
  account_id = "123456789012"
  role_name  = "GreprIntegrationRole"
  regions    = ["us-east-1", "us-west-2"]
}

# The role that Grepr assumes to read the account's EC2 instances.
resource "aws_iam_role" "grepr" {
  name = grepr_aws_integration.main.role_name
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { AWS = grepr_aws_integration.main.grepr_principal_arn }
      Action    = "sts:AssumeRole"
      Condition = { StringEquals = { "sts:ExternalId" = grepr_aws_integration.main.external_id } }
    }]
  })
}

resource "aws_iam_role_policy" "grepr_ec2_read" {
  name = "grepr-ec2-read"
  role = aws_iam_role.grepr.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["ec2:DescribeInstances", "ec2:DescribeRegions"]
      Resource = "*"
    }]
  })
}
