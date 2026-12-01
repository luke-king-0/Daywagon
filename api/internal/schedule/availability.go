package schedule

import (
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
)

// AvailabilityKey shares the existing whole-day block item with the crew
// counters. Window block changes also update this item, so one transaction
// action per date can protect all stop slots and block checks for that date.
func AvailabilityKey(d calendar.Date) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"serviceMonth": &types.AttributeValueMemberS{Value: string(d)[:7]},
		"stopId":       &types.AttributeValueMemberS{Value: string(d) + "#block#day"},
	}
}

// WindowBlockAttribute identifies a partial block on the shared service-day row.
func WindowBlockAttribute(window string) string { return "blockedWindow#" + window }

// OpenCondition checks the whole-day flag plus each specified owner window.
// A self-return uses a day-only check, with no window in the list.
func OpenCondition(windows []string, names map[string]string) string {
	cond := "attribute_not_exists(fullDay)"
	for i, w := range windows {
		alias := fmt.Sprintf("#blocked%d", i)
		names[alias] = WindowBlockAttribute(w)
		cond += " AND attribute_not_exists(" + alias + ")"
	}
	return cond
}

// OpenCheck requires the day and all specified windows to be open at commit.
func OpenCheck(table string, d calendar.Date, windows []string) types.TransactWriteItem {
	names := map[string]string{}
	cond := OpenCondition(windows, names)
	if len(names) == 0 {
		names = nil
	}
	return types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{
		TableName: &table, Key: AvailabilityKey(d), ConditionExpression: aws.String(cond), ExpressionAttributeNames: names,
	}}
}

// IsBlocked reports whether the stored day or any specified window is blocked.
func IsBlocked(row map[string]types.AttributeValue, windows []string) bool {
	if row["fullDay"] != nil {
		return true
	}
	for _, w := range windows {
		if row[WindowBlockAttribute(w)] != nil {
			return true
		}
	}
	return false
}
