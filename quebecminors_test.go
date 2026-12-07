package quebecminors_test

import (
	"slices"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"

	"github.com/jeffersongoncalves/laravel-go-privacy"
	"github.com/jeffersongoncalves/laravel-go-quebec-minors"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCurrentAgeCountsWholeYears(t *testing.T) {
	a := quebecminors.AgeAssurance{Age: 13, AssuredAt: time.Date(2024, 6, 15, 0, 0, 0, 0, time.UTC)}
	if got := a.CurrentAge(time.Date(2026, 6, 14, 0, 0, 0, 0, time.UTC)); got != 14 {
		t.Errorf("a day before = %d", got)
	}
	if got := a.CurrentAge(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)); got != 15 {
		t.Errorf("on the day = %d", got)
	}
}

func TestConsentAgeGuardiansAndProfiling(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{quebecminors.New()},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/adults", func(*web.Request) *web.Response { return web.Text("hello") }).
				Middleware(quebecminors.EnsureVerifiedAdult{})
		}},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:"}), laraveltest.RefreshDatabase)
	ctx := client.Context()
	minors := quebecminors.From(ctx)
	if minors.ConsentAge() != 14 {
		t.Errorf("consent age = %d", minors.ConsentAge())
	}
	ana, mom := privacy.NewSubject("User", 1), privacy.NewSubject("User", 2)

	if must(minors.Age(ctx, &ana)) != nil || !must(minors.TreatAsMinor(ctx, &ana)) {
		t.Error("unknown, likely access")
	}
	if must(minors.CanConsent(ctx, nil)) {
		t.Error("guest")
	}
	if _, err := minors.Assure(ctx, ana, 131, quebecminors.Document, ""); err == nil {
		t.Error("invalid age")
	}

	must(minors.Assure(ctx, ana, 30, quebecminors.SelfDeclaration, ""))
	if must(minors.IsVerifiedAdult(ctx, &ana)) || must(minors.AllowsProfiling(ctx, &ana)) {
		t.Error("self-declaration isn't reliable")
	}
	must(minors.Assure(ctx, ana, 13, quebecminors.Document, "idnow"))
	if age := must(minors.Age(ctx, &ana)); age == nil || *age != 13 {
		t.Errorf("age = %v: reliable result wins", age)
	}
	if !must(minors.BelowConsentAge(ctx, &ana)) || !must(minors.NeedsParentalConsent(ctx, ana)) ||
		!slices.Equal(must(minors.MissingParentalConsent(ctx)), []privacy.Subject{ana}) {
		t.Error("needs parental consent")
	}
	client.Command("quebec:minors").AssertFailed().
		AssertOutputContains("1 user(s) under the consent age (14) without parental consent.")

	pending := must(quebecminors.Link(ctx, ana, mom, "mother", false))
	if !must(minors.NeedsParentalConsent(ctx, ana)) {
		t.Error("unverified link")
	}
	ok(t, quebecminors.VerifyLink(ctx, &pending))
	if !must(minors.CanConsent(ctx, &ana)) || !slices.Equal(must(quebecminors.Guardians(ctx, ana)), []privacy.Subject{mom}) ||
		len(must(minors.MissingParentalConsent(ctx))) != 0 {
		t.Error("verified guardian")
	}
	if must(minors.AllowsProfiling(ctx, &ana)) {
		t.Error("still a minor")
	}
	client.Command("quebec:minors").AssertSuccessful()

	teen := privacy.NewSubject("User", 4)
	must(minors.Assure(ctx, teen, 15, quebecminors.OSSignal, ""))
	if !must(minors.CanConsent(ctx, &teen)) || !must(minors.TreatAsMinor(ctx, &teen)) || must(minors.AllowsProfiling(ctx, &teen)) {
		t.Error("14 or more consents alone, still a minor")
	}

	bob := privacy.NewSubject("User", 3)
	must(minors.Assure(ctx, bob, 40, quebecminors.VerifiableCredential, ""))
	if !must(minors.IsVerifiedAdult(ctx, &bob)) || !must(minors.AllowsProfiling(ctx, &bob)) || !must(minors.CanConsent(ctx, &bob)) {
		t.Error("verified adult")
	}

	client.Get("/adults").AssertStatus(403)
}
