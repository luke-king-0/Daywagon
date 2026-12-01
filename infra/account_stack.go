package main

import (
	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsbudgets"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsiam"
	"github.com/aws/aws-cdk-go/awscdk/v2/awssns"
	"github.com/aws/aws-cdk-go/awscdk/v2/awssnssubscriptions"
	"github.com/aws/constructs-go/constructs/v10"
	"github.com/aws/jsii-runtime-go"
)

// AccountStackProps configures the account-wide ReadyBorrow-account stack.
type AccountStackProps struct {
	Env *awscdk.Environment
	// AlertEmail receives budget notifications, budget-action alerts and the site stack's CloudWatch alarms.
	AlertEmail string
}

const (
	budgetName = "ReadyBorrow-monthly"
	// alertsTopicName is the SNS topic for CloudWatch alarms. The site stack builds its ARN from this name, so
	// deploy-dev never needs the alert email and the stacks share no CloudFormation export.
	alertsTopicName = "ReadyBorrow-alerts"
	// cdkBootstrapQualifier is the default CDK bootstrap qualifier.
	cdkBootstrapQualifier = "hnb659fds"
)

// NewAccountStack builds ReadyBorrow-account: a $5/month cost budget with email alerts and an
// automatic deny policy attached to the CDK bootstrap roles once actual spend reaches $10 (D14).
// It is account-wide: one per account, deployed to the account STAGE selects (dev is Sandbox, prod is Prod).
func NewAccountStack(scope constructs.Construct, p AccountStackProps) awscdk.Stack {
	stack := awscdk.NewStack(scope, jsii.String("ReadyBorrow-account"), &awscdk.StackProps{Env: p.Env})

	subscribers := &[]*awsbudgets.CfnBudget_SubscriberProperty{
		{SubscriptionType: jsii.String("EMAIL"), Address: jsii.String(p.AlertEmail)},
	}
	notification := func(kind string, threshold float64) *awsbudgets.CfnBudget_NotificationWithSubscribersProperty {
		return &awsbudgets.CfnBudget_NotificationWithSubscribersProperty{
			Notification: &awsbudgets.CfnBudget_NotificationProperty{
				NotificationType:   jsii.String(kind),
				ComparisonOperator: jsii.String("GREATER_THAN"),
				Threshold:          jsii.Number(threshold),
				ThresholdType:      jsii.String("PERCENTAGE"),
			},
			Subscribers: subscribers,
		}
	}

	budget := awsbudgets.NewCfnBudget(stack, jsii.String("Budget"), &awsbudgets.CfnBudgetProps{
		Budget: &awsbudgets.CfnBudget_BudgetDataProperty{
			BudgetName:  jsii.String(budgetName),
			BudgetType:  jsii.String("COST"),
			TimeUnit:    jsii.String("MONTHLY"),
			BudgetLimit: &awsbudgets.CfnBudget_SpendProperty{Amount: jsii.Number(5), Unit: jsii.String("USD")},
		},
		NotificationsWithSubscribers: &[]*awsbudgets.CfnBudget_NotificationWithSubscribersProperty{
			notification("ACTUAL", 50),
			notification("ACTUAL", 80),
			notification("ACTUAL", 100),
			notification("FORECASTED", 100),
		},
	})

	account, region := awscdk.Aws_ACCOUNT_ID(), awscdk.Aws_REGION()
	roleNames := []*string{
		awscdk.Fn_Join(jsii.String("-"), &[]*string{jsii.String("cdk-" + cdkBootstrapQualifier + "-cfn-exec-role"), account, region}),
		awscdk.Fn_Join(jsii.String("-"), &[]*string{jsii.String("cdk-" + cdkBootstrapQualifier + "-deploy-role"), account, region}),
	}

	denyPolicy := awsiam.NewManagedPolicy(stack, jsii.String("SpendDenyPolicy"), &awsiam.ManagedPolicyProps{
		Description: jsii.String("Attached by the ReadyBorrow budget action at $10 actual spend; blocks new deployments."),
		Statements: &[]awsiam.PolicyStatement{
			awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
				Effect: awsiam.Effect_DENY,
				Actions: &[]*string{
					jsii.String("cloudformation:CreateStack"),
					jsii.String("cloudformation:UpdateStack"),
					jsii.String("cloudformation:CreateChangeSet"),
					jsii.String("cloudformation:ExecuteChangeSet"),
					jsii.String("lambda:CreateFunction"),
					jsii.String("lambda:UpdateFunctionCode"),
					jsii.String("lambda:UpdateFunctionConfiguration"),
					jsii.String("s3:PutObject"),
				},
				Resources: &[]*string{jsii.String("*")},
			}),
		},
	})

	roleArns := make([]*string, len(roleNames))
	for i, n := range roleNames {
		roleArns[i] = awscdk.Fn_Join(jsii.String(""), &[]*string{jsii.String("arn:"), awscdk.Aws_PARTITION(), jsii.String(":iam::"), account, jsii.String(":role/"), n})
	}

	execRole := awsiam.NewRole(stack, jsii.String("BudgetActionRole"), &awsiam.RoleProps{
		AssumedBy:   awsiam.NewServicePrincipal(jsii.String("budgets.amazonaws.com"), nil),
		Description: jsii.String("Assumed by AWS Budgets to attach the deny policy to the CDK bootstrap roles."),
	})
	execPermissions := execRole.AddToPrincipalPolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Actions:   &[]*string{jsii.String("iam:AttachRolePolicy"), jsii.String("iam:DetachRolePolicy")},
		Resources: &roleArns,
		Conditions: &map[string]any{
			"ArnEquals": map[string]any{"iam:PolicyARN": denyPolicy.ManagedPolicyArn()},
		},
	}))

	action := awsbudgets.NewCfnBudgetsAction(stack, jsii.String("DenyDeploysAction"), &awsbudgets.CfnBudgetsActionProps{
		BudgetName:       jsii.String(budgetName),
		NotificationType: jsii.String("ACTUAL"),
		ActionType:       jsii.String("APPLY_IAM_POLICY"),
		ActionThreshold:  &awsbudgets.CfnBudgetsAction_ActionThresholdProperty{Type: jsii.String("ABSOLUTE_VALUE"), Value: jsii.Number(10)},
		ApprovalModel:    jsii.String("AUTOMATIC"),
		ExecutionRoleArn: execRole.RoleArn(),
		Definition: &awsbudgets.CfnBudgetsAction_DefinitionProperty{
			IamActionDefinition: &awsbudgets.CfnBudgetsAction_IamActionDefinitionProperty{
				PolicyArn: denyPolicy.ManagedPolicyArn(),
				Roles:     &roleNames,
			},
		},
		Subscribers: &[]*awsbudgets.CfnBudgetsAction_SubscriberProperty{
			{Type: jsii.String("EMAIL"), Address: jsii.String(p.AlertEmail)},
		},
	})
	action.Node().AddDependency(budget, execPermissions.PolicyDependable)

	alerts := awssns.NewTopic(stack, jsii.String("AlertsTopic"), &awssns.TopicProps{TopicName: jsii.String(alertsTopicName)})
	alerts.AddSubscription(awssnssubscriptions.NewEmailSubscription(jsii.String(p.AlertEmail), nil))
	// CloudWatch publishes alarm notifications as this service principal.
	alerts.AddToResourcePolicy(awsiam.NewPolicyStatement(&awsiam.PolicyStatementProps{
		Actions:    &[]*string{jsii.String("sns:Publish")},
		Principals: &[]awsiam.IPrincipal{awsiam.NewServicePrincipal(jsii.String("cloudwatch.amazonaws.com"), nil)},
		Resources:  &[]*string{alerts.TopicArn()},
		Conditions: &map[string]any{"StringEquals": map[string]any{"aws:SourceAccount": account}},
	}))

	return stack
}
