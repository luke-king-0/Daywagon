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

	"github.com/luke-king-0/ReadyBorrow/api/internal/bookings"
	"github.com/luke-king-0/ReadyBorrow/api/internal/calendar"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
	"github.com/luke-king-0/ReadyBorrow/api/internal/stock"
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

func seedBooking(t *testing.T, bs *bookings.Memory, holdID, phone string, smsUpdates bool, mut func(*bookings.Booking)) (id, tok string) {
	t.Helper()
	ctx := context.Background()
	b := bookings.Booking{
		Status:            bookings.StatusPendingPayment,
		Mode:              bookings.ModePayment,
		HoldID:            holdID,
		Trip:              stock.Trip{DropoffDate: "2026-12-20", DropoffWindow: "sat-am", PickupDate: "2026-12-27", PickupWindow: "sat-pm", Plan: "1w"},
		Contact:           bookings.Contact{Name: "Pat Doe", Phone: phone, Email: "pat@example.com"},
		Dropoff:           bookings.Address{PlaceID: "p1", Label: "1 Main St", Lat: 39.03, Lng: -84.22},
		Quote:             pricing.Result{TotalCents: 9900, DepositCents: 2500, DueLaterCents: 7400, PricingVersion: "v1"},
		SMSUpdates:        smsUpdates,
		SMSConsentAt:      "2026-12-01T14:00:00Z",
		SMSConsentVersion: ConsentVersion,
	}
	if mut != nil {
		mut(&b)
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

	idA, tokA := seedBooking(t, bs, "a0000000000000000000000000000001", "5135550101", false, nil)
	_, tokB := seedBooking(t, bs, "a0000000000000000000000000000002", "5135550102", false, nil)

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
	if msg.To != "+15135550101" || msg.Kind != KindOTP {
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

	_, tok := seedBooking(t, bs, "a0000000000000000000000000000003", "5135550103", false, nil)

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
	}); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("final guess err = %v, want ErrTooManyAttempts", err)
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

	_, tok := seedBooking(t, bs, "a0000000000000000000000000000004", "5135550104", false, nil)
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

func TestExpiredCodeRejected(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	st := NewMemory()
	fake := NewFake()
	svc := NewService(st, bs, fake, clk.Now)

	_, tok := seedBooking(t, bs, "a0000000000000000000000000000005", "5135550105", false, nil)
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

func TestLookupGenericOptOutAndMultipleBookings(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	st := NewMemory()
	fake := NewFake()
	svc := NewService(st, bs, fake, clk.Now)
	svc.SetSupportContact("support@readyborrowrentals.com")

	_, tok1 := seedBooking(t, bs, "a0000000000000000000000000000006", "5135550106", true, nil)
	_, tok2 := seedBooking(t, bs, "a0000000000000000000000000000007", "5135550106", true, func(b *bookings.Booking) {
		b.Product = "party"
		b.Trip.DropoffDate = "2026-12-22"
		b.Trip.PickupDate = "2026-12-24"
	})

	// Unknown phone returns nil (generic success) and sends nothing.
	if err := svc.Lookup(ctx, "5135559999", "https://rent.example.test", "203.0.113.10"); err != nil {
		t.Fatalf("unknown lookup = %v", err)
	}
	if len(fake.Sent()) != 0 {
		t.Fatalf("unknown lookup sent %d", len(fake.Sent()))
	}

	// Known phone sends ONE text containing both active reservation links.
	if err := svc.Lookup(ctx, "(513) 555-0106", "https://rent.example.test", "203.0.113.10"); err != nil {
		t.Fatalf("known lookup = %v", err)
	}
	if len(fake.Sent()) != 1 {
		t.Fatalf("known lookup sent %d, want 1", len(fake.Sent()))
	}
	body := fake.Sent()[0].Body
	if !strings.Contains(body, "https://rent.example.test/?manage="+tok1) || !strings.Contains(body, "https://rent.example.test/?manage="+tok2) {
		t.Fatalf("lookup body missing links: %q", body)
	}

	// STOP opts the phone out; lookup and OTP send no texts until START.
	reply, err := svc.HandleInboundKeyword(ctx, "5135550106", "stop")
	if err != nil || !strings.Contains(reply, "opted out") {
		t.Fatalf("STOP reply = %q, %v", reply, err)
	}
	if err := svc.Lookup(ctx, "5135550106", "https://rent.example.test", "203.0.113.11"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SendCode(ctx, SendCodeInput{Token: tok1, Phone: "5135550106", ClientIP: "203.0.113.11"}); err != nil {
		t.Fatal(err)
	}
	if len(fake.Sent()) != 1 {
		t.Fatalf("opted-out phone still received SMS: %d", len(fake.Sent()))
	}

	// HELP returns support contact.
	help, err := svc.HandleInboundKeyword(ctx, "5135550106", "HELP")
	if err != nil || !strings.Contains(help, "support@readyborrowrentals.com") {
		t.Fatalf("HELP reply = %q, %v", help, err)
	}

	// START opts back in.
	start, err := svc.HandleInboundKeyword(ctx, "5135550106", "START")
	if err != nil || !strings.Contains(start, "opted back in") {
		t.Fatalf("START reply = %q, %v", start, err)
	}
	if err := svc.Lookup(ctx, "5135550106", "https://rent.example.test", "203.0.113.12"); err != nil {
		t.Fatal(err)
	}
	if len(fake.Sent()) != 2 {
		t.Fatalf("after START lookup sent = %d, want 2", len(fake.Sent()))
	}
}

func TestConsentBasedConfirmationAndDayBeforeReminders(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	bs := bookings.NewMemory()
	bs.SetNow(clk.Now)
	st := NewMemory()
	fake := NewFake()
	svc := NewService(st, bs, fake, clk.Now)

	idNo, _ := seedBooking(t, bs, "a0000000000000000000000000000008", "5135550108", false, nil)
	idYes, tokYes := seedBooking(t, bs, "a0000000000000000000000000000009", "5135550109", true, func(b *bookings.Booking) {
		b.Product = "party"
	})
	bNo, _ := bs.Get(ctx, idNo)
	bYes, _ := bs.Get(ctx, idYes)

	// Without consent, neither confirmation nor reminder is sent.
	if sent, err := svc.SendConfirmation(ctx, bNo, "Sat 8–11 AM", "https://x.test/?manage=x"); err != nil || sent {
		t.Fatalf("no-consent confirmation = %v, %v", sent, err)
	}
	if sent, err := svc.SendDayBeforeReminder(ctx, bNo, bookings.LegDropoff, bNo.Trip.DropoffDate, "Sat 8–11 AM", "https://x.test/?manage=x"); err != nil || sent {
		t.Fatalf("no-consent reminder = %v, %v", sent, err)
	}
	if len(fake.Sent()) != 0 {
		t.Fatalf("sent %d without consent", len(fake.Sent()))
	}

	// With consent, confirmation is sent once (idempotent on repeat), and party copy never says totes.
	manageURL := "https://x.test/?manage=" + tokYes
	if sent, err := svc.SendConfirmation(ctx, bYes, "Sat 8–11 AM", manageURL); err != nil || !sent {
		t.Fatalf("consent confirmation = %v, %v", sent, err)
	}
	if sent, err := svc.SendConfirmation(ctx, bYes, "Sat 8–11 AM", manageURL); err != nil || sent {
		t.Fatalf("duplicate confirmation = %v, %v", sent, err)
	}
	if len(fake.Sent()) != 1 || strings.Contains(strings.ToLower(fake.Sent()[0].Body), "tote") || !strings.Contains(fake.Sent()[0].Body, "party rental") {
		t.Fatalf("confirmation body = %+v", fake.Sent())
	}

	// Reminder fails transiently on first attempt, then succeeds on retry, and deduplicates on a third run.
	fake.FailNext(1, errors.New("throttled"))
	if _, err := svc.SendDayBeforeReminder(ctx, bYes, bookings.LegDropoff, bYes.Trip.DropoffDate, "Sat 8–11 AM", manageURL); err == nil {
		t.Fatal("expected error on transient reminder failure")
	}
	if sent, err := svc.SendDayBeforeReminder(ctx, bYes, bookings.LegDropoff, bYes.Trip.DropoffDate, "Sat 8–11 AM", manageURL); err != nil || !sent {
		t.Fatalf("reminder retry = %v, %v", sent, err)
	}
	if sent, err := svc.SendDayBeforeReminder(ctx, bYes, bookings.LegDropoff, bYes.Trip.DropoffDate, "Sat 8–11 AM", manageURL); err != nil || sent {
		t.Fatalf("duplicate reminder = %v, %v", sent, err)
	}
	// A rescheduled new date gets its own reminder.
	if sent, err := svc.SendDayBeforeReminder(ctx, bYes, bookings.LegDropoff, calendar.Date("2026-12-27"), "Sun 1–4 PM", manageURL); err != nil || !sent {
		t.Fatalf("rescheduled date reminder = %v, %v", sent, err)
	}
	if len(fake.Sent()) != 3 {
		t.Fatalf("total sent = %d, want 3", len(fake.Sent()))
	}
}

func TestDevSenderAndOutbox(t *testing.T) {
	ctx := context.Background()
	clk := newClock()
	st := NewMemory()
	ds := NewDevSender(st, clk.Now)
	if _, err := ds.Send(ctx, Message{To: "+15135550100", Body: "code 123456", Kind: KindOTP, BookingID: "b1"}); err != nil {
		t.Fatal(err)
	}
	recs, err := st.ListDevSMS(ctx, clk.Now(), 10)
	if err != nil || len(recs) != 1 || recs[0].Body != "code 123456" {
		t.Fatalf("dev outbox = %+v, %v", recs, err)
	}
	clk.Advance(DevOutboxTTL + time.Second)
	recs, err = st.ListDevSMS(ctx, clk.Now(), 10)
	if err != nil || len(recs) != 0 {
		t.Fatalf("expired dev outbox = %+v, %v", recs, err)
	}
}

// fakeSMSDDB tests the AWS DynamoDB Store implementation without hitting AWS.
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
			if numVal(it, "deleteAfter") <= now || numVal(it, "guesses") >= numVal(it, "maxGuesses") {
				return nil, &types.ConditionalCheckFailedException{}
			}
		}
	}
	if in.ConditionExpression != nil && *in.ConditionExpression == "deleteAfter = :until" &&
		(!exists || numVal(it, "deleteAfter") != numVal(in.ExpressionAttributeValues, ":until")) {
		return nil, &types.ConditionalCheckFailedException{}
	}
	delete(f.items, k)
	return &dynamodb.DeleteItemOutput{}, nil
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

	// Challenge lifecycle: put, bump guess, exhaust & auto-delete, re-put, consume once.
	chal := Challenge{
		ChallengeIDHash: Hash("cid1"), BookingID: "b1", TokenHash: "th1", PhoneHash: "ph1", BrowserHash: "bh1",
		CodeHash: "ch1", Guesses: 0, MaxGuesses: 2, ExpiresAt: clk.Now().Add(ChallengeTTL),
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
	if _, err := st.GetChallenge(ctx, "k1", clk.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("exhausted challenge still present: %v", err)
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

	// Cooldown, attempts, opt-out, notification markers, dev outbox.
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
	if err := st.SetOptOut(ctx, "ph1", true, clk.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.IsOptedOut(ctx, "ph1"); err != nil || !ok {
		t.Fatalf("IsOptedOut = %v, %v", ok, err)
	}
	if first, err := st.MarkNotificationSent(ctx, "n1", clk.Now().Add(time.Hour)); err != nil || !first {
		t.Fatalf("MarkNotificationSent 1 = %v, %v", first, err)
	}
	if first, err := st.MarkNotificationSent(ctx, "n1", clk.Now().Add(time.Hour)); err != nil || first {
		t.Fatalf("MarkNotificationSent 2 = %v, %v", first, err)
	}
	if err := st.RecordDevSMS(ctx, DevRecord{ID: "1", To: "+15135550100", Body: "hi", Kind: KindOTP, SentAt: "2026-12-01T14:00:00Z"}, clk.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if recs, err := st.ListDevSMS(ctx, clk.Now(), 10); err != nil || len(recs) != 1 {
		t.Fatalf("ListDevSMS = %+v, %v", recs, err)
	}
}
