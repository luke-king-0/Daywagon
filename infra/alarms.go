package main

import (
	"github.com/aws/aws-cdk-go/awscdk/v2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awsapigatewayv2"
	"github.com/aws/aws-cdk-go/awscdk/v2/awscloudwatch"
	"github.com/aws/aws-cdk-go/awscdk/v2/awscloudwatchactions"
	"github.com/aws/aws-cdk-go/awscdk/v2/awslambda"
	"github.com/aws/aws-cdk-go/awscdk/v2/awslogs"
	"github.com/aws/aws-cdk-go/awscdk/v2/awssns"
	"github.com/aws/jsii-runtime-go"
)

// logMetricNamespace holds the metrics the API's JSON logs feed (one per alarm that has no AWS metric).
const logMetricNamespace = "ReadyBorrow"

// addAlarms adds the slice 15 alarms. Each emails the ReadyBorrow-alerts topic from the account stack
// (`make deploy-account`), found by name. Seven alarms stay inside the CloudWatch free tier of 10.
func addAlarms(stack awscdk.Stack, stage string, fn awslambda.Function, api awsapigatewayv2.HttpApi, logs awslogs.LogGroup) {
	topicArn := "arn:" + *awscdk.Aws_PARTITION() + ":sns:" + *stack.Region() + ":" + *stack.Account() + ":" + alertsTopicName
	action := awscloudwatchactions.NewSnsAction(awssns.Topic_FromTopicArn(stack, jsii.String("AlertsTopic"), jsii.String(topicArn)))
	fiveMin := awscdk.Duration_Minutes(jsii.Number(5))
	prefix := "ReadyBorrow-" + stage + "-"

	logMetric := func(id, name, pattern string) awscloudwatch.IMetric {
		f := awslogs.NewMetricFilter(stack, jsii.String(id), &awslogs.MetricFilterProps{
			LogGroup:        logs,
			FilterPattern:   awslogs.FilterPattern_Literal(jsii.String(pattern)),
			MetricNamespace: jsii.String(logMetricNamespace),
			MetricName:      jsii.String(prefix + name),
			MetricValue:     jsii.String("1"),
		})
		return f.Metric(&awscloudwatch.MetricOptions{Statistic: jsii.String("Sum"), Period: fiveMin})
	}

	alarms := []struct {
		id, name, description string
		metric                awscloudwatch.IMetric
		threshold             float64
	}{
		{"ApiErrorsAlarm", "lambda-errors", "API Lambda errors >= 5 in 5 min",
			fn.MetricErrors(&awscloudwatch.MetricOptions{Statistic: jsii.String("Sum"), Period: fiveMin}), 5},
		{"ApiThrottlesAlarm", "lambda-throttles", "API Lambda throttled at least once in 5 min",
			fn.MetricThrottles(&awscloudwatch.MetricOptions{Statistic: jsii.String("Sum"), Period: fiveMin}), 1},
		{"Api5xxAlarm", "http-5xx", "HTTP API 5xx responses >= 5 in 5 min",
			api.MetricServerError(&awscloudwatch.MetricOptions{Statistic: jsii.String("Sum"), Period: fiveMin}), 5},
		// On-demand tables throttle rarely; the SDK retries, then the API logs the error code as its kind.
		{"DynamoThrottlesAlarm", "dynamodb-throttles", "DynamoDB throttled an API call at least once in 5 min",
			logMetric("DynamoThrottlesFilter", "dynamodb-throttles",
				`{ $.level = "ERROR" && ($.kind = "ThrottlingException" || $.kind = "ProvisionedThroughputExceededException" || $.kind = "RequestLimitExceeded") }`), 1},
		// sweepExpired (httpapi/holds.go) logs this when releasing expired holds fails.
		{"HoldSweepAlarm", "hold-sweep-failed", "Expired-hold sweep failed at least once in 5 min",
			logMetric("HoldSweepFilter", "hold-sweep-failed",
				`{ $.level = "ERROR" && $.operation = "sweep_expired" }`), 1},
		{"BalanceChargeAlarm", "balance-charge-failed", "Balance or extra payment error or reconciliation mismatch in 5 min",
			logMetric("BalanceChargeFilter", "balance-charge-failed",
				`{ $.level = "ERROR" && ($.event = "balance.charge" || $.event = "extra.charge" || $.event = "balance.reconcile" || $.event = "balance.run" || $.event = "balance.skipped") }`), 1},
		{"ConfirmationEmailAlarm", "confirmation-email-failed", "A booking confirmation email is blocked or needs review",
			logMetric("ConfirmationEmailFilter", "confirmation-email-failed",
				`{ $.level = "ERROR" && $.event = "confirmation.email_failed" }`), 1},
	}
	for _, a := range alarms {
		alarm := awscloudwatch.NewAlarm(stack, jsii.String(a.id), &awscloudwatch.AlarmProps{
			AlarmName:          jsii.String(prefix + a.name),
			AlarmDescription:   jsii.String(a.description),
			Metric:             a.metric,
			Threshold:          jsii.Number(a.threshold),
			EvaluationPeriods:  jsii.Number(1),
			ComparisonOperator: awscloudwatch.ComparisonOperator_GREATER_THAN_OR_EQUAL_TO_THRESHOLD,
			TreatMissingData:   awscloudwatch.TreatMissingData_NOT_BREACHING,
		})
		alarm.AddAlarmAction(action)
		alarm.AddOkAction(action)
	}
}
