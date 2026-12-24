package integration

import (
	"context"

	"github.com/grepr/terraform-provider-grepr/internal/client/generated"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

type AWSModel struct {
	Common
	AccountID         types.String `tfsdk:"account_id"`
	RoleName          types.String `tfsdk:"role_name"`
	Regions           types.Set    `tfsdk:"regions"`
	ExternalID        types.String `tfsdk:"external_id"`
	GreprPrincipalARN types.String `tfsdk:"grepr_principal_arn"`
}

var NewAWSResource = newResource(Kind[AWSModel, generated.Aws]{
	Type:        "aws",
	Description: "Manages an AWS integration. Grepr reads the EC2 instances of the account through the role in `role_name`, and adds their tags to the hosts that its pipelines send, as Datadog's AWS integration does. Grepr doesn't test the role when the integration is saved, so you can create the role after the integration, with its `external_id` and `grepr_principal_arn`. The account can't change, so changing it replaces the integration.",
	Attributes: map[string]schema.Attribute{
		"account_id": schema.StringAttribute{
			Required:            true,
			PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			MarkdownDescription: "ID of the AWS account whose EC2 instances Grepr reads. Changing it replaces the integration.",
		},
		"role_name": schema.StringAttribute{
			Required:            true,
			MarkdownDescription: "Name of the IAM role in the account that Grepr assumes. The role must trust `grepr_principal_arn` with the condition that `sts:ExternalId` is `external_id`, and allow `ec2:DescribeInstances`, and also `ec2:DescribeRegions` when `regions` is not set.",
		},
		"regions": schema.SetAttribute{
			Optional:            true,
			ElementType:         types.StringType,
			Validators:          []validator.Set{setvalidator.NoNullValues()},
			MarkdownDescription: "AWS regions whose EC2 instances Grepr reads. When it is not set, Grepr reads every region that is enabled in the account.",
		},
		"external_id": schema.StringAttribute{
			Computed:            true,
			PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			MarkdownDescription: "External ID that Grepr sends when it assumes the role. Every AWS integration of the organization has the same one.",
		},
		"grepr_principal_arn": schema.StringAttribute{
			Computed:            true,
			PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			MarkdownDescription: "AWS principal that Grepr assumes the role as, which the role must trust.",
		},
	},
	ToPayload: func(m AWSModel, p *generated.Aws) {
		p.AccountId = m.AccountID.ValueString()
		p.RoleName = m.RoleName.ValueString()
		p.Regions = nil
		if !m.Regions.IsNull() && !m.Regions.IsUnknown() {
			regions := []string{}
			m.Regions.ElementsAs(context.Background(), &regions, false)
			p.Regions = &regions
		}
	},
	FromPayload: func(p generated.Aws, m *AWSModel) {
		m.AccountID = types.StringValue(p.AccountId)
		m.RoleName = types.StringValue(p.RoleName)
		m.ExternalID = stringValue(p.ExternalId)
		m.GreprPrincipalARN = stringValue(p.GreprPrincipalArn)
		if unsetList(p.Regions, m.Regions.IsNull()) {
			m.Regions = types.SetNull(types.StringType)
			return
		}
		m.Regions, _ = types.SetValueFrom(context.Background(), types.StringType, *p.Regions)
	},
	WriteSecrets: func(*secretWriter, AWSModel, *AWSModel) {},
})
