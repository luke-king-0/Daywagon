package notify

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

type ownerClaimDB interface {
	PutItem(context.Context, *dynamodb.PutItemInput, ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	DeleteItem(context.Context, *dynamodb.DeleteItemInput, ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
}

// DynamoOwnerClaims stores one expiring digest claim per Eastern date in the admin table.
type DynamoOwnerClaims struct {
	db    ownerClaimDB
	table string
}

// NewDynamoOwnerClaims configures the owner summary claim store.
func NewDynamoOwnerClaims(db ownerClaimDB, table string) DynamoOwnerClaims {
	return DynamoOwnerClaims{db: db, table: table}
}

func ownerClaimKey(date calendar.Date) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"kind": &types.AttributeValueMemberS{Value: "owner-digest"},
		"id":   &types.AttributeValueMemberS{Value: date.String()},
	}
}

func (s DynamoOwnerClaims) claim(ctx context.Context, date calendar.Date) (string, error) {
	token := rand.Text()
	item := ownerClaimKey(date)
	item["claimToken"] = &types.AttributeValueMemberS{Value: token}
	item["deleteAfter"] = &types.AttributeValueMemberN{Value: strconv.FormatInt(time.Now().AddDate(0, 0, 30).Unix(), 10)}
	_, err := s.db.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(s.table), Item: item,
		ConditionExpression:       aws.String("attribute_not_exists(id) OR claimToken = :token"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":token": item["claimToken"]},
	})
	var conflict *types.ConditionalCheckFailedException
	if errors.As(err, &conflict) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return token, nil
}

func (s DynamoOwnerClaims) release(ctx context.Context, date calendar.Date, token string) error {
	_, err := s.db.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(s.table), Key: ownerClaimKey(date),
		ConditionExpression: aws.String("claimToken = :token"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":token": &types.AttributeValueMemberS{Value: token},
		},
	}, func(o *dynamodb.Options) { o.Retryer = aws.NopRetryer{} })
	return err
}
