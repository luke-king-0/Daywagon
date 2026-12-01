package admin

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Key shapes, all in the one admin table: partition key kind, sort key id. Credentials and recovery codes are queried
// by kind; everything keyed by a secret uses the hash of that secret as its id. Items with a deleteAfter attribute
// (epoch seconds) expire through the table's TTL (lazy), and reads also check the expiry.
const (
	kindCredential = "credential"
	kindRecovery   = "recovery-code"
	kindMeta       = "meta" // id metaID: credCount (live credentials) and recoveryGen (the live recovery code set)
	metaID         = "meta"
	kindEnrol      = "enrol-token"
	kindSession    = "session"
	kindCeremony   = "ceremony"
	kindAttempts   = "login-attempts"
)

// client is the slice of the DynamoDB client we use. TransactWriteItems is authorised per item action, and the
// store only puts Put, Update and Delete items in it (never ConditionCheck), so the role needs no new action.
type client interface {
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	GetItem(ctx context.Context, in *dynamodb.GetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	DeleteItem(ctx context.Context, in *dynamodb.DeleteItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
	Query(ctx context.Context, in *dynamodb.QueryInput, optFns ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	TransactWriteItems(ctx context.Context, in *dynamodb.TransactWriteItemsInput, optFns ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error)
}

// AWS is a Store backed by DynamoDB.
type AWS struct {
	c     client
	table string
}

// NewAWS wraps a DynamoDB client.
func NewAWS(c *dynamodb.Client, table string) *AWS { return newAWS(c, table) }

func newAWS(c client, table string) *AWS { return &AWS{c: c, table: table} }

func key(kind, id string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"kind": str(kind), "id": str(id)}
}

// credItem is the stored shape of a credential: kind=credential, id=<credential id>.
func credItem(c Credential) map[string]types.AttributeValue {
	item := key(kindCredential, c.ID)
	item["publicKey"] = &types.AttributeValueMemberB{Value: c.PublicKey}
	item["signCount"] = num(int64(c.SignCount))
	item["userVerified"] = &types.AttributeValueMemberBOOL{Value: c.UserVerified}
	item["backupEligible"] = &types.AttributeValueMemberBOOL{Value: c.BackupEligible}
	item["backupState"] = &types.AttributeValueMemberBOOL{Value: c.BackupState}
	item["createdAt"] = str(c.CreatedAt.UTC().Format(time.RFC3339))
	if len(c.AAGUID) > 0 {
		item["aaguid"] = &types.AttributeValueMemberB{Value: c.AAGUID}
	}
	if len(c.Transports) > 0 {
		l := make([]types.AttributeValue, len(c.Transports))
		for i, t := range c.Transports {
			l[i] = str(t)
		}
		item["transports"] = &types.AttributeValueMemberL{Value: l}
	}
	if !c.LastUsedAt.IsZero() {
		item["lastUsedAt"] = str(c.LastUsedAt.UTC().Format(time.RFC3339))
	}
	return item
}

// AddCredential writes the credential and bumps META.credCount in one transaction, only if the credential is new.
func (a *AWS) AddCredential(ctx context.Context, c Credential) error {
	if err := a.ensureMeta(ctx); err != nil {
		return err
	}
	_, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
		{Put: &types.Put{TableName: &a.table, Item: credItem(c), ConditionExpression: ptr("attribute_not_exists(id)")}},
		{Update: a.bumpCount()},
	}})
	if cancelled(err, 0) {
		return ErrExists
	}
	return err
}

func (a *AWS) bumpCount() *types.Update {
	return &types.Update{
		TableName: &a.table, Key: key(kindMeta, metaID), UpdateExpression: ptr("ADD credCount :one"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":one": num(1)},
	}
}

// EnrolCredential spends the enrol token, stores the credential and bumps META.credCount in one transaction (Delete,
// Put and Update items only), so a failure can neither burn the token nor leave a credential uncounted.
func (a *AWS) EnrolCredential(ctx context.Context, tokenHash string, now time.Time, c Credential) error {
	if err := a.ensureMeta(ctx); err != nil {
		return err
	}
	_, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
		{Delete: &types.Delete{
			TableName: &a.table, Key: key(kindEnrol, tokenHash),
			ConditionExpression:       ptr("attribute_exists(id) AND #exp > :now"),
			ExpressionAttributeNames:  map[string]string{"#exp": "deleteAfter"},
			ExpressionAttributeValues: map[string]types.AttributeValue{":now": num(now.Unix())},
		}},
		{Put: &types.Put{TableName: &a.table, Item: credItem(c), ConditionExpression: ptr("attribute_not_exists(id)")}},
		{Update: a.bumpCount()},
	}})
	switch {
	case cancelled(err, 0):
		return ErrNotFound
	case cancelled(err, 1):
		return ErrExists
	}
	return err
}

// ensureMeta creates the META counter from a count of the credentials when it has none, so the count can't start
// wrong for credentials written before it existed. Losing the race to another creator is fine.
func (a *AWS) ensureMeta(ctx context.Context) error {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: key(kindMeta, metaID), ConsistentRead: ptr(true)})
	if err != nil {
		return err
	}
	if _, ok := res.Item["credCount"]; ok {
		return nil
	}
	count, _, err := a.credCount(ctx, "")
	if err != nil {
		return err
	}
	_, err = a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &a.table, Key: key(kindMeta, metaID),
		UpdateExpression:          ptr("SET credCount = :n"),
		ConditionExpression:       ptr("attribute_not_exists(credCount)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":n": num(int64(count))},
	})
	if isConditional(err) {
		return nil
	}
	return err
}

// cancelled reports whether a transaction was cancelled by a failed condition on item i.
func cancelled(err error, i int) bool {
	var tc *types.TransactionCanceledException
	if !errors.As(err, &tc) || i >= len(tc.CancellationReasons) {
		return false
	}
	c := tc.CancellationReasons[i].Code
	return c != nil && *c == "ConditionalCheckFailed"
}

// Credentials queries kind=credential.
func (a *AWS) Credentials(ctx context.Context) ([]Credential, error) {
	res, err := a.c.Query(ctx, &dynamodb.QueryInput{
		TableName:                 &a.table,
		KeyConditionExpression:    ptr("kind = :k"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":k": str(kindCredential)},
		ConsistentRead:            ptr(true),
	})
	if err != nil {
		return nil, err
	}
	out := make([]Credential, 0, len(res.Items))
	for _, it := range res.Items {
		out = append(out, credFromItem(it))
	}
	return out, nil
}

// CredentialByID reads one credential.
func (a *AWS) CredentialByID(ctx context.Context, id string) (Credential, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: key(kindCredential, id), ConsistentRead: ptr(true),
	})
	if err != nil {
		return Credential{}, err
	}
	if res.Item == nil {
		return Credential{}, ErrNotFound
	}
	return credFromItem(res.Item), nil
}

// TouchCredential updates the sign count, backup state and last-used time of an existing credential.
func (a *AWS) TouchCredential(ctx context.Context, id string, signCount uint32, backupState bool, at time.Time) error {
	_, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:           &a.table,
		Key:                 key(kindCredential, id),
		UpdateExpression:    ptr("SET signCount = :sc, backupState = :bs, lastUsedAt = :at"),
		ConditionExpression: ptr("attribute_exists(id)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":sc": num(int64(signCount)), ":bs": &types.AttributeValueMemberBOOL{Value: backupState}, ":at": str(at.UTC().Format(time.RFC3339)),
		},
	})
	if isConditional(err) {
		return ErrNotFound
	}
	return err
}

// DeleteCredential deletes the credential and decrements META.credCount in one transaction that requires
// credCount > 1, so two racing deletes can never leave none. The transaction holds only Delete and Update items.
func (a *AWS) DeleteCredential(ctx context.Context, id string) error {
	if err := a.ensureMeta(ctx); err != nil {
		return err
	}
	_, err := a.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
		{Delete: &types.Delete{TableName: &a.table, Key: key(kindCredential, id), ConditionExpression: ptr("attribute_exists(id)")}},
		{Update: &types.Update{
			TableName: &a.table, Key: key(kindMeta, metaID),
			UpdateExpression:          ptr("ADD credCount :neg"),
			ConditionExpression:       ptr("credCount > :one"),
			ExpressionAttributeValues: map[string]types.AttributeValue{":neg": num(-1), ":one": num(1)},
		}},
	}})
	switch {
	case cancelled(err, 0):
		return ErrNotFound
	case cancelled(err, 1):
		return ErrLastCredential
	}
	return err
}

// credCount counts credentials and reports whether id is among them.
func (a *AWS) credCount(ctx context.Context, id string) (n int, found bool, err error) {
	res, err := a.c.Query(ctx, &dynamodb.QueryInput{
		TableName:                 &a.table,
		KeyConditionExpression:    ptr("kind = :k"),
		ProjectionExpression:      ptr("id"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":k": str(kindCredential)},
		ConsistentRead:            ptr(true),
	})
	if err != nil {
		return 0, false, err
	}
	for _, it := range res.Items {
		if s(it, "id") == id {
			found = true
		}
	}
	return len(res.Items), found, nil
}

// PutEnrolToken writes kind=enrol-token, id=<hash> with deleteAfter. infra/admin-invite.sh writes the same shape.
func (a *AWS) PutEnrolToken(ctx context.Context, hash string, expires time.Time) error {
	item := key(kindEnrol, hash)
	item["deleteAfter"] = num(expires.Unix())
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

// CheckEnrolToken reads the token item without consuming it.
func (a *AWS) CheckEnrolToken(ctx context.Context, hash string, now time.Time) error {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: key(kindEnrol, hash), ConsistentRead: ptr(true),
	})
	if err != nil {
		return err
	}
	if res.Item == nil || n(res.Item, "deleteAfter") <= now.Unix() {
		return ErrNotFound
	}
	return nil
}

// ConsumeEnrolToken deletes the token only while it is live, so exactly one caller succeeds.
func (a *AWS) ConsumeEnrolToken(ctx context.Context, hash string, now time.Time) error {
	return a.deleteLive(ctx, kindEnrol, hash, now)
}

func (a *AWS) deleteLive(ctx context.Context, kind, id string, now time.Time) error {
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table, Key: key(kind, id),
		ConditionExpression:       ptr("attribute_exists(id) AND #exp > :now"),
		ExpressionAttributeNames:  map[string]string{"#exp": "deleteAfter"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":now": num(now.Unix())},
	})
	if isConditional(err) {
		return ErrNotFound
	}
	return err
}

// ReplaceRecoveryCodes writes the new codes under a fresh generation id, then makes that generation current with one
// update of META.recoveryGen, then deletes the old ones. Until the switch only the old set counts, so a failure part
// way leaves the previous codes (or none) in force and the stray new items inert. The switch is conditional on the
// generation read at the start, so of two concurrent replacements one wins and the other gets ErrCodesChanged and
// removes its own items.
func (a *AWS) ReplaceRecoveryCodes(ctx context.Context, hashes []string) error {
	old, err := a.recoveryGen(ctx)
	if err != nil {
		return err
	}
	gen, err := randomToken()
	if err != nil {
		return err
	}
	removeNew := func() {
		for _, h := range hashes {
			_, _ = a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &a.table, Key: key(kindRecovery, h)})
		}
	}
	for _, h := range hashes {
		item := key(kindRecovery, h)
		item["gen"] = str(gen)
		if _, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item}); err != nil {
			return err
		}
	}
	upd := &dynamodb.UpdateItemInput{
		TableName: &a.table, Key: key(kindMeta, metaID), UpdateExpression: ptr("SET recoveryGen = :g"),
		ConditionExpression:       ptr("attribute_not_exists(recoveryGen)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":g": str(gen)},
	}
	if old != "" {
		upd.ConditionExpression = ptr("attribute_not_exists(recoveryGen) OR recoveryGen = :old")
		upd.ExpressionAttributeValues[":old"] = str(old)
	}
	if _, err := a.c.UpdateItem(ctx, upd); err != nil {
		if isConditional(err) {
			removeNew()
			return ErrCodesChanged
		}
		return err
	}
	// Best effort: anything left over has an old generation, so it no longer counts or signs anyone in.
	res, err := a.c.Query(ctx, &dynamodb.QueryInput{
		TableName:                 &a.table,
		KeyConditionExpression:    ptr("kind = :k"),
		FilterExpression:          ptr("gen <> :g"),
		ProjectionExpression:      ptr("id"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":k": str(kindRecovery), ":g": str(gen)},
		ConsistentRead:            ptr(true),
	})
	if err != nil {
		return nil
	}
	for _, it := range res.Items {
		_, _ = a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &a.table, Key: key(kindRecovery, s(it, "id"))})
	}
	return nil
}

func (a *AWS) recoveryGen(ctx context.Context) (string, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: key(kindMeta, metaID), ConsistentRead: ptr(true)})
	if err != nil {
		return "", err
	}
	return s(res.Item, "recoveryGen"), nil
}

// ConsumeRecoveryCode deletes a code of the current generation.
func (a *AWS) ConsumeRecoveryCode(ctx context.Context, hash string) error {
	gen, err := a.recoveryGen(ctx)
	if err != nil {
		return err
	}
	if gen == "" {
		return ErrNotFound
	}
	_, err = a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table, Key: key(kindRecovery, hash),
		ConditionExpression:       ptr("attribute_exists(id) AND gen = :g"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":g": str(gen)},
	})
	if isConditional(err) {
		return ErrNotFound
	}
	return err
}

// CountRecoveryCodes counts the unused codes of the current generation.
func (a *AWS) CountRecoveryCodes(ctx context.Context) (int, error) {
	gen, err := a.recoveryGen(ctx)
	if err != nil || gen == "" {
		return 0, err
	}
	res, err := a.c.Query(ctx, &dynamodb.QueryInput{
		TableName:                 &a.table,
		KeyConditionExpression:    ptr("kind = :k"),
		FilterExpression:          ptr("gen = :g"),
		Select:                    types.SelectCount,
		ExpressionAttributeValues: map[string]types.AttributeValue{":k": str(kindRecovery), ":g": str(gen)},
		ConsistentRead:            ptr(true),
	})
	if err != nil {
		return 0, err
	}
	return int(res.Count), nil
}

// PutSession writes kind=session, id=<hash of id> with the method and deleteAfter.
func (a *AWS) PutSession(ctx context.Context, hash string, sess Session) error {
	item := key(kindSession, hash)
	item["method"] = str(sess.Method)
	item["deleteAfter"] = num(sess.Expires.Unix())
	if sess.CredID != "" {
		item["credId"] = str(sess.CredID)
	}
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

// GetSession reads a live session.
func (a *AWS) GetSession(ctx context.Context, hash string, now time.Time) (Session, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: key(kindSession, hash), ConsistentRead: ptr(true),
	})
	if err != nil {
		return Session{}, err
	}
	if res.Item == nil || n(res.Item, "deleteAfter") <= now.Unix() {
		return Session{}, ErrNotFound
	}
	return Session{Method: s(res.Item, "method"), CredID: s(res.Item, "credId"), Expires: time.Unix(n(res.Item, "deleteAfter"), 0)}, nil
}

// DeleteSession removes the session item; a missing one is fine.
func (a *AWS) DeleteSession(ctx context.Context, hash string) error {
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &a.table, Key: key(kindSession, hash)})
	return err
}

// DeleteSessionsExcept queries every kind=session item and deletes all but keepHash. No Scan or batch write: the
// Lambda isn't granted them. Sessions made after the query are not touched.
func (a *AWS) DeleteSessionsExcept(ctx context.Context, keepHash string) error {
	in := &dynamodb.QueryInput{
		TableName:                 &a.table,
		KeyConditionExpression:    ptr("kind = :k"),
		ProjectionExpression:      ptr("#i"),
		ExpressionAttributeNames:  map[string]string{"#i": "id"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":k": str(kindSession)},
		ConsistentRead:            ptr(true),
	}
	for {
		page, err := a.c.Query(ctx, in)
		if err != nil {
			return err
		}
		for _, it := range page.Items {
			id := s(it, "id")
			if id == keepHash {
				continue
			}
			if err := a.DeleteSession(ctx, id); err != nil {
				return err
			}
		}
		if len(page.LastEvaluatedKey) == 0 {
			return nil
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
	}
}

// PutCeremony writes kind=ceremony, id=<hash of challenge id> with the session data and deleteAfter.
func (a *AWS) PutCeremony(ctx context.Context, hash string, c Ceremony) error {
	item := key(kindCeremony, hash)
	item["ceremonyKind"] = str(c.Kind)
	item["data"] = &types.AttributeValueMemberB{Value: c.Data}
	item["deleteAfter"] = num(c.Expires.Unix())
	if c.TokenHash != "" {
		item["tokenHash"] = str(c.TokenHash)
	}
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

// TakeCeremony deletes a live ceremony and returns what it held.
func (a *AWS) TakeCeremony(ctx context.Context, hash string, now time.Time) (Ceremony, error) {
	res, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table, Key: key(kindCeremony, hash),
		ConditionExpression:       ptr("attribute_exists(id) AND #exp > :now"),
		ExpressionAttributeNames:  map[string]string{"#exp": "deleteAfter"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":now": num(now.Unix())},
		ReturnValues:              types.ReturnValueAllOld,
	})
	if isConditional(err) {
		return Ceremony{}, ErrNotFound
	}
	if err != nil {
		return Ceremony{}, err
	}
	c := Ceremony{Kind: s(res.Attributes, "ceremonyKind"), TokenHash: s(res.Attributes, "tokenHash"), Expires: time.Unix(n(res.Attributes, "deleteAfter"), 0)}
	if b, ok := res.Attributes["data"].(*types.AttributeValueMemberB); ok {
		c.Data = b.Value
	}
	return c, nil
}

// Attempts reads the live failure count at kind=login-attempts, id=<scope>.
func (a *AWS) Attempts(ctx context.Context, scope string, now time.Time) (int, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: key(kindAttempts, scope), ConsistentRead: ptr(true),
	})
	if err != nil {
		return 0, err
	}
	if res.Item == nil || n(res.Item, "deleteAfter") <= now.Unix() {
		return 0, nil
	}
	return int(n(res.Item, "count")), nil
}

// RecordFailure counts one failure. The first failure in a window sets deleteAfter; a leftover item past its ttl
// (TTL deletion is lazy) is overwritten with a fresh count of one.
func (a *AWS) RecordFailure(ctx context.Context, scope string, now time.Time, window time.Duration) (int, error) {
	end := now.Add(window).Unix()
	res, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 &a.table,
		Key:                       key(kindAttempts, scope),
		UpdateExpression:          ptr("ADD #n :one SET #exp = if_not_exists(#exp, :end)"),
		ConditionExpression:       ptr("attribute_not_exists(id) OR #exp > :now"),
		ExpressionAttributeNames:  map[string]string{"#n": "count", "#exp": "deleteAfter"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":one": num(1), ":end": num(end), ":now": num(now.Unix())},
		ReturnValues:              types.ReturnValueAllNew,
	})
	if isConditional(err) {
		item := key(kindAttempts, scope)
		item["count"] = num(1)
		item["deleteAfter"] = num(end)
		if _, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item}); err != nil {
			return 0, err
		}
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	return int(n(res.Attributes, "count")), nil
}

// ClearAttempts deletes the counter.
func (a *AWS) ClearAttempts(ctx context.Context, scope string) error {
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &a.table, Key: key(kindAttempts, scope)})
	return err
}

func credFromItem(it map[string]types.AttributeValue) Credential {
	c := Credential{
		ID:             s(it, "id"),
		SignCount:      uint32(n(it, "signCount")), // #nosec G115 -- written from a uint32
		UserVerified:   boolean(it, "userVerified"),
		BackupEligible: boolean(it, "backupEligible"),
		BackupState:    boolean(it, "backupState"),
	}
	if b, ok := it["publicKey"].(*types.AttributeValueMemberB); ok {
		c.PublicKey = b.Value
	}
	if b, ok := it["aaguid"].(*types.AttributeValueMemberB); ok {
		c.AAGUID = b.Value
	}
	if l, ok := it["transports"].(*types.AttributeValueMemberL); ok {
		for _, v := range l.Value {
			if sv, ok := v.(*types.AttributeValueMemberS); ok {
				c.Transports = append(c.Transports, sv.Value)
			}
		}
	}
	c.CreatedAt, _ = time.Parse(time.RFC3339, s(it, "createdAt"))
	c.LastUsedAt, _ = time.Parse(time.RFC3339, s(it, "lastUsedAt"))
	return c
}

func isConditional(err error) bool {
	var ce *types.ConditionalCheckFailedException
	return errors.As(err, &ce)
}

func str(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }
func num(v int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(v, 10)}
}
func ptr[T any](v T) *T { return &v }

func s(it map[string]types.AttributeValue, k string) string {
	if v, ok := it[k].(*types.AttributeValueMemberS); ok {
		return v.Value
	}
	return ""
}

func n(it map[string]types.AttributeValue, k string) int64 {
	if v, ok := it[k].(*types.AttributeValueMemberN); ok {
		i, _ := strconv.ParseInt(v.Value, 10, 64)
		return i
	}
	return 0
}

func boolean(it map[string]types.AttributeValue, k string) bool {
	v, ok := it[k].(*types.AttributeValueMemberBOOL)
	return ok && v.Value
}
