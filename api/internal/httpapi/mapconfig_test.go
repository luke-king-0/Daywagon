package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luke-king-0/ReadyBorrow/api/internal/config"
	"github.com/luke-king-0/ReadyBorrow/api/internal/pricing"
)

type fakeKeys struct {
	value   string
	err     error
	calls   int
	gotName string
}

func (f *fakeKeys) Value(_ context.Context, name string) (string, error) {
	f.calls++
	f.gotName = name
	return f.value, f.err
}

func devCfg() config.Config {
	return config.Config{Stage: "dev", Region: "us-east-1", MapKeyName: "ReadyBorrow-dev-map", Hub: pricing.Point{Lat: 39.028, Lng: -84.218}}
}

func getMapConfig(cfg config.Config, k *fakeKeys) *httptest.ResponseRecorder {
	return getWith(NewRouter(cfg, nil, nil, k, nil, nil, nil, nil, nil, nil, nil))
}

func getWith(h http.Handler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/map-config", nil))
	return rec
}

func TestMapConfigSuccessIsCached(t *testing.T) {
	k := &fakeKeys{value: "v1.public.abc"}
	h := NewRouter(devCfg(), nil, nil, k, nil, nil, nil, nil, nil, nil, nil)
	want := `{"hub":{"lat":39.028,"lng":-84.218},"stage":"dev","styleUrl":"https://maps.geo.us-east-1.amazonaws.com/v2/styles/Standard/descriptor?key=v1.public.abc"}`
	for range 2 {
		rec := getWith(h)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d body %s", rec.Code, rec.Body)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Fatalf("body = %s, want %s", got, want)
		}
	}
	if k.calls != 1 || k.gotName != "ReadyBorrow-dev-map" {
		t.Fatalf("calls = %d, name = %q", k.calls, k.gotName)
	}
}

func TestMapConfigFailureIsNotCached(t *testing.T) {
	k := &fakeKeys{err: errors.New("denied")}
	h := NewRouter(devCfg(), nil, nil, k, nil, nil, nil, nil, nil, nil, nil)
	rec := getWith(h)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "map_unavailable" {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	k.err, k.value = nil, "v1.public.abc"
	if rec := getWith(h); rec.Code != http.StatusOK {
		t.Fatalf("retry status = %d", rec.Code)
	}
}

func TestMapConfigMissingKeyName(t *testing.T) {
	cfg := devCfg()
	cfg.MapKeyName = ""
	k := &fakeKeys{value: "x"}
	rec := getMapConfig(cfg, k)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "map_unavailable" || k.calls != 0 {
		t.Fatalf("status %d body %s calls %d", rec.Code, rec.Body, k.calls)
	}
}

func TestMapConfigNilSource(t *testing.T) {
	rec := getWith(NewRouter(devCfg(), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil))
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "map_unavailable" {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
}

func TestMapConfigProdIsServed(t *testing.T) {
	cfg := devCfg()
	cfg.Stage = "prod"
	k := &fakeKeys{value: "x"}
	rec := getMapConfig(cfg, k)
	if rec.Code != http.StatusOK || k.calls != 1 || !strings.Contains(rec.Body.String(), `"stage":"prod"`) {
		t.Fatalf("status %d body %s calls %d", rec.Code, rec.Body, k.calls)
	}
}

func TestMapConfigMissingRegion(t *testing.T) {
	cfg := devCfg()
	cfg.Region = ""
	k := &fakeKeys{value: "x"}
	rec := getMapConfig(cfg, k)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "map_unavailable" || k.calls != 0 {
		t.Fatalf("status %d body %s calls %d", rec.Code, rec.Body, k.calls)
	}
}
