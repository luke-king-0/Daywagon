// Package schedule queries the shared, month-partitioned stops and blocks table.
package schedule

import (
	"context"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// Client is the DynamoDB subset Read needs.
type Client interface {
	Query(context.Context, *dynamodb.QueryInput, ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
}

// Read visits matching rows in key order, through the whole final day.
func Read(ctx context.Context, c Client, table string, from, to calendar.Date, blocks bool, visit func(map[string]types.AttributeValue)) error {
	if !from.Valid() || !to.Valid() || to < from {
		return nil
	}
	first, _ := time.Parse("2006-01", string(from)[:7])
	last, _ := time.Parse("2006-01", string(to)[:7])
	filter := "#kind <> :block"
	if blocks {
		filter = "#kind = :block"
	}
	for month := first; !month.After(last); month = month.AddDate(0, 1, 0) {
		in := &dynamodb.QueryInput{TableName: &table, KeyConditionExpression: aws.String("serviceMonth = :pk AND stopId BETWEEN :lo AND :hi"), FilterExpression: &filter, ExpressionAttributeNames: map[string]string{"#kind": "kind"}, ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: month.Format("2006-01")}, ":lo": &types.AttributeValueMemberS{Value: string(from) + "#"}, ":hi": &types.AttributeValueMemberS{Value: string(to) + "$"}, ":block": &types.AttributeValueMemberS{Value: "block"},
		}, ConsistentRead: aws.Bool(true)}
		for {
			page, err := c.Query(ctx, in)
			if err != nil {
				return err
			}
			for _, it := range page.Items {
				visit(it)
			}
			if len(page.LastEvaluatedKey) == 0 {
				break
			}
			in.ExclusiveStartKey = page.LastEvaluatedKey
		}
	}
	return nil
}
