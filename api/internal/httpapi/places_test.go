package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/places"
)

type fakeProvider struct {
	suggestions  []places.Suggestion
	place        places.Place
	err          error
	gotQuery     string
	gotID        string
	gotStorageID string
}

func (f *fakeProvider) Suggest(_ context.Context, q string) ([]places.Suggestion, error) {
	f.gotQuery = q
	return f.suggestions, f.err
}

func (f *fakeProvider) ResolveForStorage(_ context.Context, id string) (places.Place, error) {
	f.gotStorageID = id
	return f.place, f.err
}

func (f *fakeProvider) Resolve(_ context.Context, id string) (places.Place, error) {
	f.gotID = id
	return f.place, f.err
}

func get(p places.Provider, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	NewRouter(config.Config{}, p, nil, nil, nil, nil, nil, nil, nil, nil, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	return body["error"]
}

func suggestURL(q string) string { return "/api/places/suggest?q=" + url.QueryEscape(q) }

func TestSuggestInvalidQuery(t *testing.T) {
	for name, target := range map[string]string{
		"missing":     "/api/places/suggest",
		"empty":       suggestURL(""),
		"short":       suggestURL("ab"),
		"short after": suggestURL("  ab  "),
		"long":        suggestURL(strings.Repeat("a", 101)),
	} {
		rec := get(&fakeProvider{}, target)
		if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_query" {
			t.Errorf("%s: status %d body %s", name, rec.Code, rec.Body)
		}
	}
}

func TestSuggestTrimsAndReturns(t *testing.T) {
	f := &fakeProvider{suggestions: []places.Suggestion{{PlaceID: "p1", Label: "1 Main St"}}}
	rec := get(f, suggestURL("  1 main  "))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if f.gotQuery != "1 main" {
		t.Fatalf("query = %q", f.gotQuery)
	}
	want := `{"suggestions":[{"placeId":"p1","label":"1 Main St"}]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestSuggestEmptyIsArray(t *testing.T) {
	rec := get(&fakeProvider{}, suggestURL("nowhere"))
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != `{"suggestions":[]}` {
		t.Fatalf("status %d body %s", rec.Code, got)
	}
}

func TestSuggestProviderError(t *testing.T) {
	rec := get(&fakeProvider{err: errors.New("boom")}, suggestURL("abc"))
	if rec.Code != http.StatusBadGateway || errCode(t, rec) != "lookup_unavailable" {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

func TestResolveSuccess(t *testing.T) {
	f := &fakeProvider{place: places.Place{PlaceID: "p1", Label: "1 Main St", Lat: 39.5, Lng: -84.25}}
	rec := get(f, "/api/places/p1")
	if rec.Code != http.StatusOK || f.gotID != "p1" {
		t.Fatalf("status %d id %q", rec.Code, f.gotID)
	}
	want := `{"placeId":"p1","label":"1 Main St","lat":39.5,"lng":-84.25}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestResolveInvalidID(t *testing.T) {
	rec := get(&fakeProvider{}, "/api/places/"+strings.Repeat("a", 513))
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_place_id" {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

func TestResolveNotFound(t *testing.T) {
	rec := get(&fakeProvider{err: places.ErrNotFound}, "/api/places/p1")
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "not_found" {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

func TestResolveProviderError(t *testing.T) {
	rec := get(&fakeProvider{err: errors.New("boom")}, "/api/places/p1")
	if rec.Code != http.StatusBadGateway || errCode(t, rec) != "lookup_unavailable" {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

func TestNilProviderIs503(t *testing.T) {
	for _, target := range []string{suggestURL("abc"), "/api/places/p1"} {
		rec := get(nil, target)
		if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "lookup_unavailable" {
			t.Errorf("%s: status %d body %s", target, rec.Code, rec.Body)
		}
	}
}

func TestHealthWorksWithNilProvider(t *testing.T) {
	if rec := get(nil, "/api/health"); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestAcceptedEdges(t *testing.T) {
	for name, target := range map[string]string{
		"three chars":    suggestURL("abc"),
		"100 ascii":      suggestURL(strings.Repeat("a", 100)),
		"100 runes":      suggestURL(strings.Repeat("é", 100)),
		"512-char place": "/api/places/" + strings.Repeat("a", 512),
	} {
		if rec := get(&fakeProvider{}, target); rec.Code != http.StatusOK {
			t.Errorf("%s: status %d body %s", name, rec.Code, rec.Body)
		}
	}
}

func TestSuggestRejects101Runes(t *testing.T) {
	rec := get(&fakeProvider{}, suggestURL(strings.Repeat("é", 101)))
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_query" {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

func TestResolveNotFoundLogsInfo(t *testing.T) {
	buf := requestLogBuffer(t)
	get(&fakeProvider{err: places.ErrNotFound}, "/api/places/p1")
	found := false
	for _, r := range readRequestLogs(t, buf) {
		if r["event"] == "places.resolve" {
			found = true
			if r["level"] != "INFO" {
				t.Errorf("places.resolve level = %v, want INFO (user input, not a fault)", r["level"])
			}
		}
	}
	if !found {
		t.Error("no places.resolve log")
	}
}
