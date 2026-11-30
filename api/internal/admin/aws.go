package admin

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Key shapes, all in the one table. Credentials and recovery codes share the partition pk=ADMIN so a Query finds
// them; everything keyed by a secret uses the hash of that secret in the pk. Items with a ttl attribute expire
// through the table's TTL (lazy), and reads also check the expiry.
const (
	adminPK        = "ADMIN"
	credPrefix     = "CRED#"
	recoveryPrefix = "RECOVERY#"
	metaSK         = "META" // pk=ADMIN: credCount (live credentials) and recoveryGen (the live recovery code set)
	enrolPrefix    = "ADMINENROL#"
	enrolSK        = "ENROL"
	sessionPrefix  = "ADMINSESSION#"
	sessionSK      = "SESSION"
	ceremonyPrefix = "ADMINCEREMONY#"
	ceremonySK     = "CEREMONY"
	attemptPrefix  = "ADMINATTEMPT#"
	attemptSK      = "ATTEMPT"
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

func key(pk, sk string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": str(pk), "sk": str(sk)}
}

// credItem is the stored shape of a credential: pk=ADMIN, sk=CRED#<id>.
func credItem(c Credential) map[string]types.AttributeValue {
	item := key(adminPK, credPrefix+c.ID)
	item["publicKey"] = &types.AttributeValueMemberB{Value: c.PublicKey}
	item["signCount"] = num(int64(c.SignCount))
	item["uv"] = &types.AttributeValueMemberBOOL{Value: c.UserVerified}
	item["be"] = &types.AttributeValueMemberBOOL{Value: c.BackupEligible}
	item["bs"] = &types.AttributeValueMemberBOOL{Value: c.BackupState}
	item["createdAt"] = str(c.CreatedAt.UTC().Format(time.RFC3339))
	item["type"] = str("admin_credential") // legacy discriminator; nothing reads it
	item["recordType"] = str("adminCredential")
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
		{Put: &types.Put{TableName: &a.table, Item: credItem(c), ConditionExpression: ptr("attribute_not_exists(pk)")}},
		{Update: a.bumpCount()},
	}})
	if cancelled(err, 0) {
		return ErrExists
	}
	return err
}

func (a *AWS) bumpCount() *types.Update {
	return &types.Update{
		TableName: &a.table, Key: key(adminPK, metaSK), UpdateExpression: ptr("ADD credCount :one"),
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
			TableName: &a.table, Key: key(enrolPrefix+tokenHash, enrolSK),
			ConditionExpression:       ptr("attribute_exists(pk) AND #ttl > :now"),
			ExpressionAttributeNames:  map[string]string{"#ttl": "ttl"},
			ExpressionAttributeValues: map[string]types.AttributeValue{":now": num(now.Unix())},
		}},
		{Put: &types.Put{TableName: &a.table, Item: credItem(c), ConditionExpression: ptr("attribute_not_exists(pk)")}},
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
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: key(adminPK, metaSK), ConsistentRead: ptr(true)})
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
		TableName: &a.table, Key: key(adminPK, metaSK),
		UpdateExpression:          ptr("SET credCount = :n, recordType = :t"),
		ConditionExpression:       ptr("attribute_not_exists(credCount)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":n": num(int64(count)), ":t": str("adminMeta")},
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

// Credentials queries pk=ADMIN with sk beginning CRED#.
func (a *AWS) Credentials(ctx context.Context) ([]Credential, error) {
	res, err := a.c.Query(ctx, &dynamodb.QueryInput{
		TableName:                 &a.table,
		KeyConditionExpression:    ptr("pk = :pk AND begins_with(sk, :p)"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str(adminPK), ":p": str(credPrefix)},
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
		TableName: &a.table, Key: key(adminPK, credPrefix+id), ConsistentRead: ptr(true),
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
		Key:                 key(adminPK, credPrefix+id),
		UpdateExpression:    ptr("SET signCount = :sc, bs = :bs, lastUsedAt = :at"),
		ConditionExpression: ptr("attribute_exists(pk)"),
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
		{Delete: &types.Delete{TableName: &a.table, Key: key(adminPK, credPrefix+id), ConditionExpression: ptr("attribute_exists(pk)")}},
		{Update: &types.Update{
			TableName: &a.table, Key: key(adminPK, metaSK),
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
		KeyConditionExpression:    ptr("pk = :pk AND begins_with(sk, :p)"),
		ProjectionExpression:      ptr("sk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str(adminPK), ":p": str(credPrefix)},
		ConsistentRead:            ptr(true),
	})
	if err != nil {
		return 0, false, err
	}
	for _, it := range res.Items {
		if s(it, "sk") == credPrefix+id {
			found = true
		}
	}
	return len(res.Items), found, nil
}

// PutEnrolToken writes pk=ADMINENROL#<hash>, sk=ENROL with a ttl. infra/admin-invite.sh writes the same shape.
func (a *AWS) PutEnrolToken(ctx context.Context, hash string, expires time.Time) error {
	item := key(enrolPrefix+hash, enrolSK)
	item["recordType"] = str("adminEnrolToken")
	item["ttl"] = num(expires.Unix())
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

// CheckEnrolToken reads the token item without consuming it.
func (a *AWS) CheckEnrolToken(ctx context.Context, hash string, now time.Time) error {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: key(enrolPrefix+hash, enrolSK), ConsistentRead: ptr(true),
	})
	if err != nil {
		return err
	}
	if res.Item == nil || n(res.Item, "ttl") <= now.Unix() {
		return ErrNotFound
	}
	return nil
}

// ConsumeEnrolToken deletes the token only while it is live, so exactly one caller succeeds.
func (a *AWS) ConsumeEnrolToken(ctx context.Context, hash string, now time.Time) error {
	return a.deleteLive(ctx, enrolPrefix+hash, enrolSK, now)
}

func (a *AWS) deleteLive(ctx context.Context, pk, sk string, now time.Time) error {
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table, Key: key(pk, sk),
		ConditionExpression:       ptr("attribute_exists(pk) AND #ttl > :now"),
		ExpressionAttributeNames:  map[string]string{"#ttl": "ttl"},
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
			_, _ = a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &a.table, Key: key(adminPK, recoveryPrefix+h)})
		}
	}
	for _, h := range hashes {
		item := key(adminPK, recoveryPrefix+h)
		item["gen"] = str(gen)
		item["type"] = str("admin_recovery") // legacy discriminator; nothing reads it
		item["recordType"] = str("adminRecoveryCode")
		if _, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item}); err != nil {
			return err
		}
	}
	upd := &dynamodb.UpdateItemInput{
		TableName: &a.table, Key: key(adminPK, metaSK), UpdateExpression: ptr("SET recoveryGen = :g"),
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
		KeyConditionExpression:    ptr("pk = :pk AND begins_with(sk, :p)"),
		FilterExpression:          ptr("gen <> :g"),
		ProjectionExpression:      ptr("sk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str(adminPK), ":p": str(recoveryPrefix), ":g": str(gen)},
		ConsistentRead:            ptr(true),
	})
	if err != nil {
		return nil
	}
	for _, it := range res.Items {
		_, _ = a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &a.table, Key: key(adminPK, s(it, "sk"))})
	}
	return nil
}

func (a *AWS) recoveryGen(ctx context.Context) (string, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &a.table, Key: key(adminPK, metaSK), ConsistentRead: ptr(true)})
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
		TableName: &a.table, Key: key(adminPK, recoveryPrefix+hash),
		ConditionExpression:       ptr("attribute_exists(pk) AND gen = :g"),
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
		KeyConditionExpression:    ptr("pk = :pk AND begins_with(sk, :p)"),
		FilterExpression:          ptr("gen = :g"),
		Select:                    types.SelectCount,
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": str(adminPK), ":p": str(recoveryPrefix), ":g": str(gen)},
		ConsistentRead:            ptr(true),
	})
	if err != nil {
		return 0, err
	}
	return int(res.Count), nil
}

// PutSession writes pk=ADMINSESSION#<hash of id>, sk=SESSION with the method and a ttl.
func (a *AWS) PutSession(ctx context.Context, hash string, sess Session) error {
	item := key(sessionPrefix+hash, sessionSK)
	item["recordType"] = str("adminSession")
	item["method"] = str(sess.Method)
	item["ttl"] = num(sess.Expires.Unix())
	if sess.CredID != "" {
		item["credId"] = str(sess.CredID)
	}
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

// GetSession reads a live session.
func (a *AWS) GetSession(ctx context.Context, hash string, now time.Time) (Session, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: key(sessionPrefix+hash, sessionSK), ConsistentRead: ptr(true),
	})
	if err != nil {
		return Session{}, err
	}
	if res.Item == nil || n(res.Item, "ttl") <= now.Unix() {
		return Session{}, ErrNotFound
	}
	return Session{Method: s(res.Item, "method"), CredID: s(res.Item, "credId"), Expires: time.Unix(n(res.Item, "ttl"), 0)}, nil
}

// DeleteSession removes the session item; a missing one is fine.
func (a *AWS) DeleteSession(ctx context.Context, hash string) error {
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &a.table, Key: key(sessionPrefix+hash, sessionSK)})
	return err
}

// PutCeremony writes pk=ADMINCEREMONY#<hash of challenge id>, sk=CEREMONY with the session data and a ttl.
func (a *AWS) PutCeremony(ctx context.Context, hash string, c Ceremony) error {
	item := key(ceremonyPrefix+hash, ceremonySK)
	item["recordType"] = str("adminCeremony")
	item["kind"] = str(c.Kind)
	item["data"] = &types.AttributeValueMemberB{Value: c.Data}
	item["ttl"] = num(c.Expires.Unix())
	if c.TokenHash != "" {
		item["tokenHash"] = str(c.TokenHash)
	}
	_, err := a.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &a.table, Item: item})
	return err
}

// TakeCeremony deletes a live ceremony and returns what it held.
func (a *AWS) TakeCeremony(ctx context.Context, hash string, now time.Time) (Ceremony, error) {
	res, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &a.table, Key: key(ceremonyPrefix+hash, ceremonySK),
		ConditionExpression:       ptr("attribute_exists(pk) AND #ttl > :now"),
		ExpressionAttributeNames:  map[string]string{"#ttl": "ttl"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":now": num(now.Unix())},
		ReturnValues:              types.ReturnValueAllOld,
	})
	if isConditional(err) {
		return Ceremony{}, ErrNotFound
	}
	if err != nil {
		return Ceremony{}, err
	}
	c := Ceremony{Kind: s(res.Attributes, "kind"), TokenHash: s(res.Attributes, "tokenHash"), Expires: time.Unix(n(res.Attributes, "ttl"), 0)}
	if b, ok := res.Attributes["data"].(*types.AttributeValueMemberB); ok {
		c.Data = b.Value
	}
	return c, nil
}

// Attempts reads the live failure count at pk=ADMINATTEMPT#<scope>, sk=ATTEMPT.
func (a *AWS) Attempts(ctx context.Context, scope string, now time.Time) (int, error) {
	res, err := a.c.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: &a.table, Key: key(attemptPrefix+scope, attemptSK), ConsistentRead: ptr(true),
	})
	if err != nil {
		return 0, err
	}
	if res.Item == nil || n(res.Item, "ttl") <= now.Unix() {
		return 0, nil
	}
	return int(n(res.Item, "count")), nil
}

// RecordFailure counts one failure. The first failure in a window sets the ttl; a leftover item past its ttl
// (TTL deletion is lazy) is overwritten with a fresh count of one.
func (a *AWS) RecordFailure(ctx context.Context, scope string, now time.Time, window time.Duration) (int, error) {
	end := now.Add(window).Unix()
	res, err := a.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 &a.table,
		Key:                       key(attemptPrefix+scope, attemptSK),
		UpdateExpression:          ptr("ADD #n :one SET #ttl = if_not_exists(#ttl, :end), recordType = :t"),
		ConditionExpression:       ptr("attribute_not_exists(pk) OR #ttl > :now"),
		ExpressionAttributeNames:  map[string]string{"#n": "count", "#ttl": "ttl"},
		ExpressionAttributeValues: map[string]types.AttributeValue{":one": num(1), ":end": num(end), ":now": num(now.Unix()), ":t": str("adminLoginAttempts")},
		ReturnValues:              types.ReturnValueAllNew,
	})
	if isConditional(err) {
		item := key(attemptPrefix+scope, attemptSK)
		item["recordType"] = str("adminLoginAttempts")
		item["count"] = num(1)
		item["ttl"] = num(end)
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
	_, err := a.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &a.table, Key: key(attemptPrefix+scope, attemptSK)})
	return err
}

func credFromItem(it map[string]types.AttributeValue) Credential {
	c := Credential{
		ID:             s(it, "sk")[len(credPrefix):],
		SignCount:      uint32(n(it, "signCount")), // #nosec G115 -- written from a uint32
		UserVerified:   boolean(it, "uv"),
		BackupEligible: boolean(it, "be"),
		BackupState:    boolean(it, "bs"),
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
