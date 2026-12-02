package sms

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/luke-king-0/Daywagon/api/internal/bookings"
	"github.com/luke-king-0/Daywagon/api/internal/pricing"
	"github.com/luke-king-0/Daywagon/api/internal/stock"
)

var otpRe = regexp.MustCompile(`\b(\d{6})\b`)

func extractCode(t *testing.T, body string) string {
	t.Helper()
	m := otpRe.FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no 6-digit code in %q", body)
	}
	return m[1]
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *testClock {
	return &testClock{now: time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func seedBooking(t *testing.T, bs *bookings.Memory, holdID, phone string) (id, tok string) {
	t.Helper()
	ctx := context.Background()
	b := bookings.Booking{
		Status:  bookings.StatusPendingPayment,
		Mode:    bookings.ModePayment,
		HoldID:  holdID,
		Trip:    stock.Trip{DropoffDate: "2026-12-20", DropoffWindow: "sat-am", PickupDate: "2026-12-27", PickupWindow: "sat-pm", Plan: "1w"},
		Contact: bookings.Contact{Name: "Pat Doe", Phone: phone, Email: "pat@example.com"},
		Dropoff: bookings.Address{PlaceID: "p1", Label: "1 Main St", Lat: 39.03, Lng: -84.22},
		Quote:   pricing.Result{TotalCents: 9900, DepositCents: 2500, DueLaterCents: 7400, PricingVersion: "v1"},
	}
	id, err := bs.Create(ctx, b, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := bs.SetStatus(ctx, id, bookings.StatusPendingPayment, bookings.StatusConfirmed); err != nil {
		t.Fatal(err)
	}
	tok, _, err = bs.ManageToken(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return id, tok
}

func TestSendVerifyBrowserPhoneAndBookingBinding(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	st := NewMemory()
	fake := NewFake()
	svc := NewService(st, bs, fake, clk.Now)

	idA, tokA := seedBooking(t, bs, "a0000000000000000000000000000001", "5135550101")
	_, tokB := seedBooking(t, bs, "a0000000000000000000000000000002", "5135550102")

	// Wrong phone on Booking A gets generic success and sends NO SMS.
	resWrong, err := svc.SendCode(ctx, SendCodeInput{Token: tokA, Phone: "5135550199", ClientIP: "203.0.113.1"})
	if err != nil || resWrong.ChallengeID == "" || resWrong.BrowserSecret == "" {
		t.Fatalf("wrong phone send = %+v, %v", resWrong, err)
	}
	if len(fake.Sent()) != 0 {
		t.Fatalf("wrong phone sent %d texts, want 0", len(fake.Sent()))
	}

	// Real phone on Booking A sends one OTP SMS.
	resA, err := svc.SendCode(ctx, SendCodeInput{Token: tokA, Phone: "(513) 555-0101", ClientIP: "203.0.113.2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.Sent()) != 1 {
		t.Fatalf("sent = %d, want 1", len(fake.Sent()))
	}
	msg := fake.Sent()[0]
	if msg.To != "+15135550101" {
		t.Fatalf("msg = %+v", msg)
	}
	codeA := extractCode(t, msg.Body)

	// Fresh browser (forwarded link + intercepted code) fails verification.
	if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
		Token: tokA, Phone: "5135550101", ChallengeID: resA.ChallengeID, Code: codeA, BrowserSecret: "", ClientIP: "203.0.113.3",
	}); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("fresh browser err = %v, want ErrInvalidCode", err)
	}
	otherBrowser, _ := randomToken()
	if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
		Token: tokA, Phone: "5135550101", ChallengeID: resA.ChallengeID, Code: codeA, BrowserSecret: otherBrowser, ClientIP: "203.0.113.3",
	}); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("other browser err = %v, want ErrInvalidCode", err)
	}

	// Different booking token fails verification.
	if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
		Token: tokB, Phone: "5135550101", ChallengeID: resA.ChallengeID, Code: codeA, BrowserSecret: resA.BrowserSecret, ClientIP: "203.0.113.2",
	}); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("wrong booking err = %v, want ErrInvalidCode", err)
	}

	// Matching browser, phone, booking, challenge and code succeeds and issues a session.
	vr, err := svc.VerifyCode(ctx, VerifyCodeInput{
		Token: tokA, Phone: "5135550101", ChallengeID: resA.ChallengeID, Code: codeA, BrowserSecret: resA.BrowserSecret, ClientIP: "203.0.113.2",
	})
	if err != nil || vr.SessionID == "" {
		t.Fatalf("verify = %+v, %v", vr, err)
	}

	// Replaying the same code immediately fails (single-use).
	if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
		Token: tokA, Phone: "5135550101", ChallengeID: resA.ChallengeID, Code: codeA, BrowserSecret: resA.BrowserSecret, ClientIP: "203.0.113.2",
	}); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("replay err = %v, want ErrInvalidCode", err)
	}

	// Session authorizes Booking A, NOT Booking B (cross-booking isolation).
	gotA, err := svc.VerifySession(ctx, vr.SessionID, tokA)
	if err != nil || gotA.ID != idA {
		t.Fatalf("VerifySession(A) = %q, %v", gotA.ID, err)
	}
	if _, err := svc.VerifySession(ctx, vr.SessionID, tokB); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("VerifySession(B) = %v, want ErrUnauthorized", err)
	}

	// Session expires after SessionTTL.
	clk.Advance(SessionTTL + time.Second)
	if _, err := svc.VerifySession(ctx, vr.SessionID, tokA); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired session err = %v, want ErrUnauthorized", err)
	}
}

func TestResendInvalidatesOldCodeAndCapsSendsAndGuesses(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	st := NewMemory()
	fake := NewFake()
	svc := NewService(st, bs, fake, clk.Now)

	_, tok := seedBooking(t, bs, "a0000000000000000000000000000003", "5135550103")

	// Transient sender failure does not consume cooldown; retry succeeds cleanly.
	fake.FailNext(1, errors.New("provider timeout"))
	if _, err := svc.SendCode(ctx, SendCodeInput{Token: tok, Phone: "5135550103", ClientIP: "203.0.113.5"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("transient fail err = %v, want ErrUnavailable", err)
	}
	r1, err := svc.SendCode(ctx, SendCodeInput{Token: tok, Phone: "5135550103", ClientIP: "203.0.113.5"})
	if err != nil {
		t.Fatalf("retry after failure = %v", err)
	}
	code1 := extractCode(t, fake.Sent()[0].Body)

	// Resend inside cooldown returns CooldownError.
	var cdErr *CooldownError
	if _, err := svc.SendCode(ctx, SendCodeInput{Token: tok, Phone: "5135550103", BrowserSecret: r1.BrowserSecret, ClientIP: "203.0.113.5"}); !errors.As(err, &cdErr) || cdErr.RetryAfterSeconds() < 1 {
		t.Fatalf("cooldown err = %v, want CooldownError", err)
	}

	// Advance past cooldown and resend; old code1 must no longer verify, code2 must work.
	clk.Advance(ResendCooldown + time.Second)
	r2, err := svc.SendCode(ctx, SendCodeInput{Token: tok, Phone: "5135550103", BrowserSecret: r1.BrowserSecret, ClientIP: "203.0.113.5"})
	if err != nil {
		t.Fatal(err)
	}
	code2 := extractCode(t, fake.Sent()[1].Body)
	if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
		Token: tok, Phone: "5135550103", ChallengeID: r1.ChallengeID, Code: code1, BrowserSecret: r1.BrowserSecret, ClientIP: "203.0.113.5",
	}); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("old code after resend = %v, want ErrInvalidCode", err)
	}

	// Guess cap: MaxGuessesPerChallenge wrong guesses exhausts the challenge.
	wrong := "000000"
	if code2 == wrong {
		wrong = "111111"
	}
	for i := 0; i < MaxGuessesPerChallenge-1; i++ {
		if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
			Token: tok, Phone: "5135550103", ChallengeID: r2.ChallengeID, Code: wrong, BrowserSecret: r2.BrowserSecret, ClientIP: "203.0.113.5",
		}); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("guess %d err = %v, want ErrInvalidCode", i, err)
		}
	}
	if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
		Token: tok, Phone: "5135550103", ChallengeID: r2.ChallengeID, Code: wrong, BrowserSecret: r2.BrowserSecret, ClientIP: "203.0.113.5",
	}); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("final guess err = %v, want ErrInvalidCode", err)
	}
	// Even the real code2 no longer works once the challenge is exhausted.
	if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
		Token: tok, Phone: "5135550103", ChallengeID: r2.ChallengeID, Code: code2, BrowserSecret: r2.BrowserSecret, ClientIP: "203.0.113.5",
	}); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("exhausted challenge with real code = %v, want ErrInvalidCode", err)
	}

	// Send cap: after MaxSendsPerBooking sends in the window, further sends are rejected with ErrTooManyAttempts.
	// Two texts and one provider failure consumed three attempts.
	for i := 0; i < MaxSendsPerBooking-3; i++ {
		clk.Advance(ResendCooldown + time.Second)
		if _, err := svc.SendCode(ctx, SendCodeInput{Token: tok, Phone: "5135550103", BrowserSecret: r2.BrowserSecret, ClientIP: "203.0.113.5"}); err != nil {
			t.Fatalf("send %d err = %v", i, err)
		}
	}
	clk.Advance(ResendCooldown + time.Second)
	if _, err := svc.SendCode(ctx, SendCodeInput{Token: tok, Phone: "5135550103", BrowserSecret: r2.BrowserSecret, ClientIP: "203.0.113.5"}); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("over send cap err = %v, want ErrTooManyAttempts", err)
	}
}

func TestConcurrentVerifyOnlyAllowsOneWinner(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	st := NewMemory()
	fake := NewFake()
	svc := NewService(st, bs, fake, clk.Now)

	_, tok := seedBooking(t, bs, "a0000000000000000000000000000004", "5135550104")
	res, err := svc.SendCode(ctx, SendCodeInput{Token: tok, Phone: "5135550104", ClientIP: "203.0.113.9"})
	if err != nil {
		t.Fatal(err)
	}
	code := extractCode(t, fake.Sent()[0].Body)

	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
				Token: tok, Phone: "5135550104", ChallengeID: res.ChallengeID, Code: code, BrowserSecret: res.BrowserSecret, ClientIP: "203.0.113.9",
			}); err == nil {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("concurrent verify wins = %d, want exactly 1", wins.Load())
	}
}

type countedOTP struct {
	OTPProvider
	checks atomic.Int32
}

func (n *countedOTP) Check(ctx context.Context, phone, reference, code string) (bool, error) {
	n.checks.Add(1)
	return n.OTPProvider.Check(ctx, phone, reference, code)
}

func TestNotifyChecksAreCappedEvenWithConcurrentWrongCodes(t *testing.T) {
	ctx := t.Context()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	_, token := seedBooking(t, bs, "a000000000000000000000000000000b", "5135550110")
	fake := NewFake()
	otp := &countedOTP{OTPProvider: fake}
	svc := NewService(NewMemory(), bs, otp, clk.Now)
	challenge, err := svc.SendCode(ctx, SendCodeInput{Token: token, Phone: "5135550110"})
	if err != nil {
		t.Fatal(err)
	}
	wrong := "000000"
	if extractCode(t, fake.Sent()[0].Body) == wrong {
		wrong = "111111"
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			_, err := svc.VerifyCode(ctx, VerifyCodeInput{Token: token, Phone: "5135550110", ChallengeID: challenge.ChallengeID,
				BrowserSecret: challenge.BrowserSecret, Code: wrong})
			if !errors.Is(err, ErrInvalidCode) && !errors.Is(err, ErrTooManyAttempts) {
				t.Errorf("unexpected check result: %v", err)
			}
		})
	}
	wg.Wait()
	if calls := otp.checks.Load(); calls != MaxGuessesPerChallenge {
		t.Fatalf("managed provider got %d checks, want %d", calls, MaxGuessesPerChallenge)
	}
}

func TestLastReservedAttemptMayConsumeAValidCode(t *testing.T) {
	ctx := t.Context()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	_, token := seedBooking(t, bs, "a000000000000000000000000000000c", "5135550111")
	fake := NewFake()
	svc := NewService(NewMemory(), bs, fake, clk.Now)
	challenge, err := svc.SendCode(ctx, SendCodeInput{Token: token, Phone: "5135550111"})
	if err != nil {
		t.Fatal(err)
	}
	code, wrong := extractCode(t, fake.Sent()[0].Body), "000000"
	if code == wrong {
		wrong = "111111"
	}
	in := VerifyCodeInput{Token: token, Phone: "5135550111", ChallengeID: challenge.ChallengeID, BrowserSecret: challenge.BrowserSecret, Code: wrong}
	for range MaxGuessesPerChallenge - 1 {
		if _, err := svc.VerifyCode(ctx, in); !errors.Is(err, ErrInvalidCode) {
			t.Fatal(err)
		}
	}
	in.Code = code
	if _, err := svc.VerifyCode(ctx, in); err != nil {
		t.Fatalf("last allowed check rejected a valid code: %v", err)
	}
}

func TestExpiredCodeRejected(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	st := NewMemory()
	fake := NewFake()
	svc := NewService(st, bs, fake, clk.Now)

	_, tok := seedBooking(t, bs, "a0000000000000000000000000000005", "5135550105")
	res, err := svc.SendCode(ctx, SendCodeInput{Token: tok, Phone: "5135550105"})
	if err != nil {
		t.Fatal(err)
	}
	code := extractCode(t, fake.Sent()[0].Body)
	clk.Advance(ChallengeTTL + time.Second)
	if _, err := svc.VerifyCode(ctx, VerifyCodeInput{
		Token: tok, Phone: "5135550105", ChallengeID: res.ChallengeID, Code: code, BrowserSecret: res.BrowserSecret,
	}); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("expired code err = %v, want ErrInvalidCode", err)
	}
}

func TestVerifiedDirectoryOnlyOpensReservationsOnTheSamePhone(t *testing.T) {
	ctx := t.Context()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	state := NewMemory()
	fake := NewDevOTP(state, clk.Now)
	svc := NewService(state, bs, fake, clk.Now)
	id, token := seedBooking(t, bs, "a0000000000000000000000000000008", "5135550100")
	_, second := seedBooking(t, bs, "a0000000000000000000000000000009", "5135550100")
	_, other := seedBooking(t, bs, "a000000000000000000000000000000a", "5135550199")
	if _, err := svc.Directory(ctx, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("private lookup read = %v", err)
	}
	request, err := svc.SendCode(ctx, SendCodeInput{Phone: "5135550100"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendCode(ctx, SendCodeInput{Phone: "5135550198"}); err != nil {
		t.Fatal(err)
	}
	if len(state.consents) != 1 || state.consents[0].PhoneHash != bookings.HashPhone("5135550100") ||
		state.consents[0].Version != verificationDisclosureVersion || state.consents[0].ExpiresAt.Sub(clk.Now()) != consentTTL {
		t.Fatal("only the matched code request should record the consent disclosure")
	}
	rows, err := svc.DevOutbox(ctx, 30)
	if err != nil || len(rows) != 1 || rows[0].To != "+15135550100" || strings.Contains(rows[0].Body, token) {
		t.Fatalf("fake code delivery = %v (%v)", rows, err)
	}
	grant, err := svc.VerifyCode(ctx, VerifyCodeInput{Phone: "5135550100", ChallengeID: request.ChallengeID,
		BrowserSecret: request.BrowserSecret, Code: extractCode(t, rows[0].Body)})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := svc.Directory(ctx, grant.SessionID)
	if err != nil || len(entries) != 2 {
		t.Fatalf("list = %v (%v)", entries, err)
	}
	if _, err := svc.VerifySession(ctx, grant.SessionID, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("directory authorized direct manage read: %v", err)
	}
	if _, err := svc.OpenFromDirectory(ctx, grant.SessionID, other); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("directory opened another phone's booking: %v", err)
	}
	opened, err := svc.OpenFromDirectory(ctx, grant.SessionID, token)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := svc.VerifySession(ctx, opened.SessionID, token); err != nil || b.ID != id {
		t.Fatalf("approved session = %v (%v)", b.ID, err)
	}
	if _, err := svc.VerifySession(ctx, opened.SessionID, second); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("booking session authorized another booking on the same phone: %v", err)
	}
	if _, err := svc.Directory(ctx, opened.SessionID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("booking session authorized directory read: %v", err)
	}
	if _, err := svc.Directory(ctx, grant.SessionID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("redeemed directory grant authorized another read: %v", err)
	}
}

type fakeSMSDDB struct {
	mu    sync.Mutex
	items map[string]map[string]types.AttributeValue
}

func newFakeSMSDDB() *fakeSMSDDB {
	return &fakeSMSDDB{items: map[string]map[string]types.AttributeValue{}}
}

func (f *fakeSMSDDB) k(key map[string]types.AttributeValue) string {
	return strVal(key, "kind") + "|" + strVal(key, "id")
}

func (f *fakeSMSDDB) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.k(in.Item)
	if in.ConditionExpression != nil && *in.ConditionExpression == "attribute_not_exists(id)" {
		if _, exists := f.items[k]; exists {
			return nil, &types.ConditionalCheckFailedException{}
		}
	}
	if in.ConditionExpression != nil && strings.Contains(*in.ConditionExpression, "deleteAfter <= :now") {
		if it := f.items[k]; it != nil && numVal(it, "deleteAfter") > numVal(in.ExpressionAttributeValues, ":now") {
			return nil, &types.ConditionalCheckFailedException{}
		}
	}
	cp := make(map[string]types.AttributeValue, len(in.Item))
	for ak, av := range in.Item {
		cp[ak] = av
	}
	f.items[k] = cp
	return &dynamodb.PutItemOutput{}, nil
}

func (f *fakeSMSDDB) GetItem(_ context.Context, in *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, ok := f.items[f.k(in.Key)]
	if !ok {
		return &dynamodb.GetItemOutput{}, nil
	}
	return &dynamodb.GetItemOutput{Item: it}, nil
}

func (f *fakeSMSDDB) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.k(in.Key)
	it, exists := f.items[k]
	cond := ""
	if in.ConditionExpression != nil {
		cond = *in.ConditionExpression
	}
	if strings.Contains(cond, "challengeIdHash = :cid") {
		now := numVal(in.ExpressionAttributeValues, ":now")
		if !exists || strVal(it, "challengeIdHash") != strVal(in.ExpressionAttributeValues, ":cid") ||
			numVal(it, "deleteAfter") <= now || numVal(it, "guesses") >= numVal(it, "maxGuesses") {
			return nil, &types.ConditionalCheckFailedException{}
		}
		it["guesses"] = num(numVal(it, "guesses") + 1)
		return &dynamodb.UpdateItemOutput{Attributes: it}, nil
	}
	// Attempts counter update
	now := numVal(in.ExpressionAttributeValues, ":now")
	if exists && numVal(it, "deleteAfter") <= now {
		return nil, &types.ConditionalCheckFailedException{}
	}
	if !exists {
		it = map[string]types.AttributeValue{
			"kind":        in.Key["kind"],
			"id":          in.Key["id"],
			"count":       num(0),
			"deleteAfter": in.ExpressionAttributeValues[":end"],
		}
		f.items[k] = it
	}
	it["count"] = num(numVal(it, "count") + 1)
	return &dynamodb.UpdateItemOutput{Attributes: it}, nil
}

func (f *fakeSMSDDB) DeleteItem(_ context.Context, in *dynamodb.DeleteItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.k(in.Key)
	it, exists := f.items[k]
	if in.ConditionExpression != nil && strings.Contains(*in.ConditionExpression, "challengeIdHash = :cid") {
		if !exists || strVal(it, "challengeIdHash") != strVal(in.ExpressionAttributeValues, ":cid") {
			return nil, &types.ConditionalCheckFailedException{}
		}
		if strings.Contains(*in.ConditionExpression, "#exp > :now") {
			now := numVal(in.ExpressionAttributeValues, ":now")
			if numVal(it, "deleteAfter") <= now {
				return nil, &types.ConditionalCheckFailedException{}
			}
		}
	}
	if in.ConditionExpression != nil && *in.ConditionExpression == "deleteAfter = :until" &&
		(!exists || numVal(it, "deleteAfter") != numVal(in.ExpressionAttributeValues, ":until")) {
		return nil, &types.ConditionalCheckFailedException{}
	}
	if in.ConditionExpression != nil && strings.Contains(*in.ConditionExpression, "bookingId = :empty") &&
		(!exists || numVal(it, "deleteAfter") <= numVal(in.ExpressionAttributeValues, ":now") || strVal(it, "bookingId") != "" || strVal(it, "tokenHash") != "") {
		return nil, &types.ConditionalCheckFailedException{}
	}
	delete(f.items, k)
	return &dynamodb.DeleteItemOutput{}, nil
}

func (f *fakeSMSDDB) TransactWriteItems(_ context.Context, in *dynamodb.TransactWriteItemsInput, _ ...func(*dynamodb.Options)) (*dynamodb.TransactWriteItemsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	grant, session := in.TransactItems[0].Delete, in.TransactItems[1].Put
	item := f.items[f.k(grant.Key)]
	values := grant.ExpressionAttributeValues
	if item == nil || numVal(item, "deleteAfter") <= numVal(values, ":now") ||
		strVal(item, "bookingId") != "" || strVal(item, "tokenHash") != strVal(values, ":hold") ||
		strVal(item, "phoneHash") != strVal(values, ":phone") || strVal(item, "browserHash") != strVal(values, ":browser") {
		return nil, &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: ptr("ConditionalCheckFailed")}}}
	}
	if f.items[f.k(session.Item)] != nil {
		return nil, &types.TransactionCanceledException{CancellationReasons: []types.CancellationReason{{Code: ptr("None")}, {Code: ptr("ConditionalCheckFailed")}}}
	}
	delete(f.items, f.k(grant.Key))
	f.items[f.k(session.Item)] = session.Item
	return &dynamodb.TransactWriteItemsOutput{}, nil
}

func TestCheckoutExchangeRequiresScopeAndRetainsGrantOnFailedIssuance(t *testing.T) {
	for name, store := range map[string]Store{"memory": NewMemory(), "aws": newAWS(newFakeSMSDDB(), "admin")} {
		t.Run(name, func(t *testing.T) {
			now := newClock().Now()
			scope := Session{TokenHash: "hold", PhoneHash: "phone", BrowserHash: "browser", ExpiresAt: now.Add(CheckoutGrantTTL)}
			session := Session{BookingID: "booking", TokenHash: "manage", PhoneHash: scope.PhoneHash, ExpiresAt: now.Add(SessionTTL)}
			if err := store.PutSession(t.Context(), "grant", scope); err != nil {
				t.Fatal(err)
			}
			if err := store.PutSession(t.Context(), "taken", session); err != nil {
				t.Fatal(err)
			}
			wrongScopes := []Session{scope, scope, scope}
			wrongScopes[0].TokenHash = "wrong"
			wrongScopes[1].PhoneHash = "wrong"
			wrongScopes[2].BrowserHash = "wrong"
			for _, wrong := range wrongScopes {
				if err := store.ExchangeCheckout(t.Context(), "grant", wrong, now, "new", session); !errors.Is(err, ErrNotFound) {
					t.Fatalf("wrong scope got %v", err)
				}
			}
			if err := store.ExchangeCheckout(t.Context(), "grant", scope, scope.ExpiresAt, "new", session); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expired grant got %v", err)
			}
			if err := store.ExchangeCheckout(t.Context(), "grant", scope, now, "taken", session); err == nil || errors.Is(err, ErrNotFound) {
				t.Fatalf("failed session issuance got %v", err)
			}
			if err := store.ExchangeCheckout(t.Context(), "grant", scope, now, "new", session); err != nil {
				t.Fatalf("grant lost on issuance failure: %v", err)
			}
			if got, err := store.GetSession(t.Context(), "new", now); err != nil || got.BookingID != session.BookingID || got.TokenHash != session.TokenHash {
				t.Fatalf("issued session = %+v, %v", got, err)
			}
			if err := store.ExchangeCheckout(t.Context(), "grant", scope, now, "next", session); !errors.Is(err, ErrNotFound) {
				t.Fatalf("replayed grant got %v", err)
			}
		})
	}
}

func (f *fakeSMSDDB) Query(_ context.Context, in *dynamodb.QueryInput, _ ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	wantKind := strVal(in.ExpressionAttributeValues, ":k")
	var out []map[string]types.AttributeValue
	for _, it := range f.items {
		if strVal(it, "kind") == wantKind {
			out = append(out, it)
		}
	}
	return &dynamodb.QueryOutput{Items: out}, nil
}

func TestAWSStoreSemanticsMatchMemory(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	st := newAWS(newFakeSMSDDB(), "readyborrow-dev-admin")

	// Challenge lifecycle: put, bump guess, exhaust, re-put, consume once.
	chal := Challenge{
		ChallengeIDHash: Hash("cid1"), BookingID: "b1", TokenHash: "th1", PhoneHash: "ph1", BrowserHash: "bh1",
		ProviderReference: "provider-reference", Guesses: 0, MaxGuesses: 2, ExpiresAt: clk.Now().Add(ChallengeTTL),
	}
	if err := st.PutChallenge(ctx, "k1", chal); err != nil {
		t.Fatal(err)
	}
	if g, err := st.BumpChallengeGuess(ctx, "k1", chal.ChallengeIDHash, clk.Now()); err != nil || g != 1 {
		t.Fatalf("bump 1 = %d, %v", g, err)
	}
	if g, err := st.BumpChallengeGuess(ctx, "k1", chal.ChallengeIDHash, clk.Now()); err != nil || g != 2 {
		t.Fatalf("bump 2 = %d, %v", g, err)
	}
	if _, err := st.BumpChallengeGuess(ctx, "k1", chal.ChallengeIDHash, clk.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("exhausted challenge allowed a further guess: %v", err)
	}

	chal.ChallengeIDHash = Hash("cid2")
	if err := st.PutChallenge(ctx, "k1", chal); err != nil {
		t.Fatal(err)
	}
	if err := st.ConsumeChallenge(ctx, "k1", chal.ChallengeIDHash, clk.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.ConsumeChallenge(ctx, "k1", chal.ChallengeIDHash, clk.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second consume = %v, want ErrNotFound", err)
	}

	// Session put, read, expire, delete.
	sess := Session{BookingID: "b1", TokenHash: "th1", PhoneHash: "ph1", ExpiresAt: clk.Now().Add(time.Hour)}
	if err := st.PutSession(ctx, "sh1", sess); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetSession(ctx, "sh1", clk.Now()); err != nil || got.BookingID != "b1" {
		t.Fatalf("GetSession = %+v, %v", got, err)
	}
	if _, err := st.GetSession(ctx, "sh1", clk.Now().Add(2*time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired GetSession = %v", err)
	}

	directory := Session{PhoneHash: "ph1", ExpiresAt: clk.Now().Add(DirectoryTTL)}
	if err := st.PutSession(ctx, "directory", directory); err != nil {
		t.Fatal(err)
	}
	if err := st.ConsumeDirectory(ctx, "sh1", clk.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("booking session accepted as directory: %v", err)
	}
	if err := st.ConsumeDirectory(ctx, "directory", clk.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.ConsumeDirectory(ctx, "directory", clk.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("directory was not single-use: %v", err)
	}

	// Cooldown, attempts and dev outbox.
	if ok, err := st.ClaimCooldown(ctx, "cd1", clk.Now(), clk.Now().Add(30*time.Second)); err != nil || !ok {
		t.Fatal(err)
	}
	if until, err := st.CooldownUntil(ctx, "cd1", clk.Now()); err != nil || until.IsZero() {
		t.Fatalf("CooldownUntil = %v, %v", until, err)
	}
	if n, err := st.RecordAttempt(ctx, "a1", clk.Now(), time.Minute); err != nil || n != 1 {
		t.Fatalf("RecordAttempt 1 = %d, %v", n, err)
	}
	if n, err := st.RecordAttempt(ctx, "a1", clk.Now().Add(2*time.Minute), time.Minute); err != nil || n != 1 {
		t.Fatalf("RecordAttempt after window = %d, %v", n, err)
	}
	if err := st.RecordDevSMS(ctx, DevRecord{ID: "1", To: "+15135550100", Body: "hi", SentAt: "2026-12-01T14:00:00Z"}, clk.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if recs, err := st.ListDevSMS(ctx, clk.Now(), 10); err != nil || len(recs) != 1 {
		t.Fatalf("ListDevSMS = %+v, %v", recs, err)
	}
}

func TestCheckoutGrantDynamoRoundTripPreservesBrowserBinding(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	state := newAWS(newFakeSMSDDB(), "admin")
	svc := NewService(state, bookings.NewMemory(), NewFake(), clock.Now)
	holdID := strings.Repeat("a", 32)
	browser, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	result, err := svc.issueSession(ctx, Session{
		TokenHash: (checkoutScope{holdID: holdID}).scopeHash(""), PhoneHash: bookings.HashPhone("5135550100"),
		BrowserHash: Hash("browser:" + browser),
	}, CheckoutGrantTTL)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.AuthorizeCheckout(ctx, result.SessionID, browser, holdID, "1-513-555-0100"); err != nil {
		t.Fatalf("DynamoDB checkout grant did not authorize its browser and phone: %v", err)
	}
	if _, err := svc.Directory(ctx, result.SessionID); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("DynamoDB checkout grant authorized a directory lookup: %v", err)
	}
	clock.Advance(CheckoutGrantTTL)
	if err := svc.AuthorizeCheckout(ctx, result.SessionID, browser, holdID, "5135550100"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired DynamoDB checkout grant: %v", err)
	}
}
