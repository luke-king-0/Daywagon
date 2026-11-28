package main

import (
	"testing"

	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/assertions"
	"github.com/aws/jsii-runtime-go"
)

const testAlertEmail = "dummy-alert-address"

func synthAccount(t *testing.T) assertions.Template {
	t.Helper()
	stack := NewAccountStack(awscdk.NewApp(nil), AccountStackProps{AlertEmail: testAlertEmail})
	return assertions.Template_FromStack(stack, nil)
}

func notif(kind string, threshold int) any {
	return assertions.Match_ObjectLike(m(map[string]any{
		"Notification": map[string]any{
			"NotificationType":   kind,
			"ComparisonOperator": "GREATER_THAN",
			"Threshold":          threshold,
			"ThresholdType":      "PERCENTAGE",
		},
		"Subscribers": []any{map[string]any{"SubscriptionType": "EMAIL", "Address": testAlertEmail}},
	}))
}

func TestBudget(t *testing.T) {
	tpl := synthAccount(t)
	tpl.ResourceCountIs(jsii.String("AWS::Budgets::Budget"), jsii.Number(1))
	tpl.HasResourceProperties(jsii.String("AWS::Budgets::Budget"), m(map[string]any{
		"Budget": map[string]any{
			"BudgetType":  "COST",
			"TimeUnit":    "MONTHLY",
			"BudgetLimit": map[string]any{"Amount": 5, "Unit": "USD"},
		},
		"NotificationsWithSubscribers": []any{
			notif("ACTUAL", 50), notif("ACTUAL", 80), notif("ACTUAL", 100), notif("FORECASTED", 100),
		},
	}))
}

func TestBudgetAction(t *testing.T) {
	tpl := synthAccount(t)
	tpl.ResourceCountIs(jsii.String("AWS::Budgets::BudgetsAction"), jsii.Number(1))
	tpl.HasResourceProperties(jsii.String("AWS::Budgets::BudgetsAction"), m(map[string]any{
		"BudgetName":       "ReadyBorrow-monthly",
		"NotificationType": "ACTUAL",
		"ActionType":       "APPLY_IAM_POLICY",
		"ApprovalModel":    "AUTOMATIC",
		"ActionThreshold":  map[string]any{"Type": "ABSOLUTE_VALUE", "Value": 10},
		"ExecutionRoleArn": assertions.Match_AnyValue(),
		"Subscribers":      []any{map[string]any{"Type": "EMAIL", "Address": testAlertEmail}},
		"Definition": map[string]any{
			"IamActionDefinition": map[string]any{
				"PolicyArn": assertions.Match_AnyValue(),
				"Roles": []any{
					map[string]any{"Fn::Join": []any{"-", []any{
						"cdk-hnb659fds-cfn-exec-role", map[string]any{"Ref": "AWS::AccountId"}, map[string]any{"Ref": "AWS::Region"},
					}}},
					map[string]any{"Fn::Join": []any{"-", []any{
						"cdk-hnb659fds-deploy-role", map[string]any{"Ref": "AWS::AccountId"}, map[string]any{"Ref": "AWS::Region"},
					}}},
				},
			},
		},
	}))
}

func TestDenyPolicy(t *testing.T) {
	tpl := synthAccount(t)
	tpl.ResourceCountIs(jsii.String("AWS::IAM::ManagedPolicy"), jsii.Number(1))
	tpl.HasResourceProperties(jsii.String("AWS::IAM::ManagedPolicy"), m(map[string]any{
		"PolicyDocument": map[string]any{
			"Statement": []any{map[string]any{
				"Effect": "Deny",
				"Action": []any{
					"cloudformation:CreateStack",
					"cloudformation:UpdateStack",
					"cloudformation:CreateChangeSet",
					"cloudformation:ExecuteChangeSet",
					"lambda:CreateFunction",
					"lambda:UpdateFunctionCode",
					"lambda:UpdateFunctionConfiguration",
					"s3:PutObject",
				},
				"Resource": "*",
			}},
		},
	}))
}

func TestExecutionRole(t *testing.T) {
	tpl := synthAccount(t)
	tpl.ResourceCountIs(jsii.String("AWS::IAM::Role"), jsii.Number(1))
	tpl.HasResourceProperties(jsii.String("AWS::IAM::Role"), m(map[string]any{
		"AssumeRolePolicyDocument": map[string]any{
			"Statement": []any{map[string]any{
				"Effect":    "Allow",
				"Action":    "sts:AssumeRole",
				"Principal": map[string]any{"Service": "budgets.amazonaws.com"},
			}},
		},
	}))
	tpl.HasResourceProperties(jsii.String("AWS::IAM::Policy"), m(map[string]any{
		"PolicyDocument": map[string]any{
			"Statement": []any{assertions.Match_ObjectLike(m(map[string]any{
				"Effect": "Allow",
				"Action": []any{"iam:AttachRolePolicy", "iam:DetachRolePolicy"},
			}))},
		},
	}))
}
