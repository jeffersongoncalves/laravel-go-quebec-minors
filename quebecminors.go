// Package quebecminors is Quebec Law 25 minors for Laravel for Go: keep the age from age checks
// that expire (never the document or birth date), require the consent of the person having
// parental authority or the tutor under 14 (ss. 4.1 and 14) through a verified guardian link, treat
// users with no age result as minors when the service is likely used by them, keep profiling
// technology off for anyone but reliably verified adults (s. 8.1), and guard routes with
// EnsureVerifiedAdult.
package quebecminors

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"slices"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/console"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"
	"go.laravel.com/web"

	"github.com/jeffersongoncalves/laravel-go-privacy"
)

// AssuranceMethod is how an age was checked.
type AssuranceMethod string

const (
	// SelfDeclaration is never a reliable age check.
	SelfDeclaration AssuranceMethod = "self_declaration"
	// OSSignal is the operating system's age signal.
	OSSignal AssuranceMethod = "os_signal"
	// StoreSignal is the app store's age signal.
	StoreSignal          AssuranceMethod = "store_signal"
	Document             AssuranceMethod = "document"
	FacialEstimation     AssuranceMethod = "facial_estimation"
	VerifiableCredential AssuranceMethod = "verifiable_credential"
	// Guardian is the age stated by a linked, verified guardian.
	Guardian AssuranceMethod = "guardian"
)

// Config is the package config.
type Config struct {
	// ConsentAge (QUEBEC_MINORS_CONSENT_AGE, default 14): under it, the person having parental
	// authority or the tutor consents (ss. 4.1 and 14).
	ConsentAge int
	// ReliableMethods count as reliable age checks. Never self-declaration.
	ReliableMethods []AssuranceMethod
	// ValidFor is how long a result stays valid, per method (missing or zero = forever).
	ValidFor map[AssuranceMethod]privacy.Period
	// LikelyAccess (QUEBEC_MINORS_LIKELY_ACCESS, default true): the service is likely used by
	// minors, so users with no age result are treated as minors where it matters.
	LikelyAccess bool
	// VerifyURL (QUEBEC_MINORS_VERIFY_URL) is where EnsureVerifiedAdult sends users; empty = 403.
	VerifyURL string
	// UserKind is the privacy.Subject kind of the logged-in user (auth.ID) in the middleware;
	// default User.
	UserKind string
}

// DefaultConfig is 14, the reliable methods, 30 days for signals and a year for the rest.
func DefaultConfig() Config {
	return Config{
		ConsentAge:      14,
		ReliableMethods: []AssuranceMethod{OSSignal, StoreSignal, Document, FacialEstimation, VerifiableCredential},
		ValidFor: map[AssuranceMethod]privacy.Period{
			SelfDeclaration: privacy.Years(1), OSSignal: privacy.Days(30), StoreSignal: privacy.Days(30),
			Document: privacy.Years(1), FacialEstimation: privacy.Years(1), VerifiableCredential: privacy.Years(1),
			Guardian: privacy.Years(1),
		},
		LikelyAccess: true,
		UserKind:     "User",
	}
}

// Package registers the migration and quebec:minors.
type Package struct {
	configure []func(cfg *Config)
	config    Config
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *Package {
	p := &Package{configure: configure, config: DefaultConfig()}
	for _, c := range configure {
		c(&p.config)
	}
	return p
}

// Register reads QUEBEC_MINORS_*, adds the migration, the command and the service.
func (p *Package) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := DefaultConfig()
	cfg.ConsentAge = env.Int("QUEBEC_MINORS_CONSENT_AGE", cfg.ConsentAge)
	cfg.LikelyAccess = env.Bool("QUEBEC_MINORS_LIKELY_ACCESS", true)
	cfg.VerifyURL = env.String("QUEBEC_MINORS_VERIFY_URL", "")
	for _, c := range p.configure {
		c(&cfg)
	}
	p.config = cfg
	app.Services(p)
	app.Migrations(Migrations...)
	app.Commands(&MinorsCommand{})
	return nil
}

// From resolves the registered service.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

func now(ctx context.Context) time.Time { return date.Now(ctx).UTC() }

// AgeAssurance is one age check: the age at AssuredAt, never what was used to reach it (collect
// only what is necessary, s. 5).
type AgeAssurance struct {
	ID          int64
	SubjectType string
	SubjectID   string
	Age         int
	Method      AssuranceMethod
	Provider    *string
	AssuredAt   time.Time
	ExpiresAt   *time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (AgeAssurance) TableName() string { return "quebec_age_assurances" }

func (a AgeAssurance) valid(at time.Time) bool { return a.ExpiresAt == nil || a.ExpiresAt.After(at) }

// CurrentAge is the checked age plus the whole years since the check (a lower bound).
func (a AgeAssurance) CurrentAge(at time.Time) int {
	then, at := a.AssuredAt.UTC(), at.UTC()
	years := at.Year() - then.Year()
	if at.Month() < then.Month() || at.Month() == then.Month() && at.Day() < then.Day() {
		years--
	}
	return a.Age + max(years, 0)
}

// GuardianLink links a minor to the person having parental authority or the tutor. Only a
// verified, unrevoked link counts.
type GuardianLink struct {
	ID           int64
	MinorType    string
	MinorID      string
	GuardianType string
	GuardianID   string
	Relationship *string
	VerifiedAt   *time.Time
	RevokedAt    *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func (GuardianLink) TableName() string { return "quebec_guardian_links" }

func (l GuardianLink) IsActive() bool { return l.VerifiedAt != nil && l.RevokedAt == nil }

// VerifyLink marks the link as checked.
func VerifyLink(ctx context.Context, l *GuardianLink) error {
	return model.Update(ctx, l, db.Values{"verified_at": now(ctx)})
}

// RevokeLink revokes the link.
func RevokeLink(ctx context.Context, l *GuardianLink) error {
	return model.Update(ctx, l, db.Values{"revoked_at": now(ctx)})
}

// Assure records the result of an age check; provider may be empty. Pass the age, never the
// document.
func (p *Package) Assure(ctx context.Context, subject privacy.Subject, age int, method AssuranceMethod, provider string) (AgeAssurance, error) {
	if age < 0 || age > 130 {
		return AgeAssurance{}, fmt.Errorf("quebecminors: invalid age [%d]", age)
	}
	at := now(ctx)
	a := AgeAssurance{SubjectType: subject.Kind, SubjectID: subject.ID, Age: age, Method: method, AssuredAt: at}
	if provider != "" {
		a.Provider = &provider
	}
	if period := p.config.ValidFor[method]; !period.IsZero() {
		expires := at.AddDate(period.Years, period.Months, period.Days)
		a.ExpiresAt = &expires
	}
	err := model.Create(ctx, &a)
	return a, err
}

// decide returns the subject's age (nil when unknown) and whether a reliable method backs it.
// Reliable results outweigh self-declaration; among the counted results, the youngest wins (the
// most protective reading).
func (p *Package) decide(ctx context.Context, subject *privacy.Subject) (*int, bool, error) {
	if subject == nil {
		return nil, false, nil
	}
	all, err := model.Query[AgeAssurance]().WhereEq("subject_type", subject.Kind).WhereEq("subject_id", subject.ID).Get(ctx)
	if err != nil {
		return nil, false, err
	}
	at := now(ctx)
	var valid, reliable []AgeAssurance
	for _, a := range all {
		if !a.valid(at) {
			continue
		}
		valid = append(valid, a)
		if slices.Contains(p.config.ReliableMethods, a.Method) {
			reliable = append(reliable, a)
		}
	}
	counted := valid
	if reliable != nil {
		counted = reliable
	}
	var age *int
	for _, a := range counted {
		if current := a.CurrentAge(at); age == nil || current < *age {
			age = &current
		}
	}
	return age, reliable != nil, nil
}

// Age is the subject's current age, nil when unknown (nil subject or no valid result).
func (p *Package) Age(ctx context.Context, subject *privacy.Subject) (*int, error) {
	age, _, err := p.decide(ctx, subject)
	return age, err
}

// IsVerifiedAdult reports that a reliable method says 18 or more.
func (p *Package) IsVerifiedAdult(ctx context.Context, subject *privacy.Subject) (bool, error) {
	age, reliable, err := p.decide(ctx, subject)
	return reliable && age != nil && *age >= 18, err
}

// TreatAsMinor reports a known minor, or an unknown age when the service is likely used by
// children.
func (p *Package) TreatAsMinor(ctx context.Context, subject *privacy.Subject) (bool, error) {
	return p.under(ctx, subject, 18)
}

// ConsentAge is the age under which the person having parental authority or the tutor consents
// (ss. 4.1 and 14): 14.
func (p *Package) ConsentAge() int { return p.config.ConsentAge }

// BelowConsentAge reports an age under ConsentAge (unknown counts as under when LikelyAccess).
func (p *Package) BelowConsentAge(ctx context.Context, subject *privacy.Subject) (bool, error) {
	return p.under(ctx, subject, p.config.ConsentAge)
}

func (p *Package) under(ctx context.Context, subject *privacy.Subject, limit int) (bool, error) {
	age, err := p.Age(ctx, subject)
	if age == nil {
		return p.config.LikelyAccess, err
	}
	return *age < limit, err
}

// NeedsParentalConsent: personal information about a minor under 14 may not be collected from
// them, nor used on their consent alone, without the consent of the person having parental
// authority or the tutor, unless collecting it is clearly for the minor's benefit (ss. 4.1 and
// 14). Here: a verified guardian link.
func (p *Package) NeedsParentalConsent(ctx context.Context, subject privacy.Subject) (bool, error) {
	below, err := p.BelowConsentAge(ctx, &subject)
	if err != nil || !below {
		return false, err
	}
	has, err := HasGuardian(ctx, subject)
	return !has, err
}

// CanConsent reports a subject who may consent alone (false for nil).
func (p *Package) CanConsent(ctx context.Context, subject *privacy.Subject) (bool, error) {
	if subject == nil {
		return false, nil
	}
	needs, err := p.NeedsParentalConsent(ctx, *subject)
	return !needs, err
}

// AllowsProfiling: profiling technology is off by default (s. 8.1) and the highest
// confidentiality settings apply by default (s. 9.1): keep it for verified adults.
func (p *Package) AllowsProfiling(ctx context.Context, subject *privacy.Subject) (bool, error) {
	return p.IsVerifiedAdult(ctx, subject)
}

func activeLinks(minor privacy.Subject) *model.Builder[GuardianLink] {
	return model.Query[GuardianLink]().WhereEq("minor_type", minor.Kind).WhereEq("minor_id", minor.ID).
		WhereNotNull("verified_at").WhereNull("revoked_at")
}

// HasGuardian reports an active guardian link.
func HasGuardian(ctx context.Context, minor privacy.Subject) (bool, error) {
	return activeLinks(minor).Exists(ctx)
}

// Link links a minor to the person having parental authority or the tutor. Only a verified link
// counts (or call VerifyLink once checked).
func Link(ctx context.Context, minor, guardian privacy.Subject, relationship string, verified bool) (GuardianLink, error) {
	l := GuardianLink{MinorType: minor.Kind, MinorID: minor.ID, GuardianType: guardian.Kind, GuardianID: guardian.ID}
	if relationship != "" {
		l.Relationship = &relationship
	}
	if verified {
		at := now(ctx)
		l.VerifiedAt = &at
	}
	err := model.Create(ctx, &l)
	return l, err
}

// Guardians returns the minor's active guardians.
func Guardians(ctx context.Context, minor privacy.Subject) ([]privacy.Subject, error) {
	links, err := activeLinks(minor).Get(ctx)
	guardians := make([]privacy.Subject, len(links))
	for i, l := range links {
		guardians[i] = privacy.Subject{Kind: l.GuardianType, ID: l.GuardianID}
	}
	return guardians, err
}

// MissingParentalConsent lists the subjects with a valid age result below the consent age and no
// verified guardian.
func (p *Package) MissingParentalConsent(ctx context.Context) ([]privacy.Subject, error) {
	// ponytail: loads every result; paginate by subject if the table grows large.
	all, err := model.Query[AgeAssurance]().OrderBy("id").Get(ctx)
	if err != nil {
		return nil, err
	}
	at := now(ctx)
	var subjects []privacy.Subject
	for _, a := range all {
		s := privacy.Subject{Kind: a.SubjectType, ID: a.SubjectID}
		if a.valid(at) && !slices.Contains(subjects, s) {
			subjects = append(subjects, s)
		}
	}
	missing := []privacy.Subject{}
	for _, s := range subjects {
		needs, err := p.NeedsParentalConsent(ctx, s)
		if err != nil {
			return nil, err
		}
		if needs {
			missing = append(missing, s)
		}
	}
	return missing, nil
}

// EnsureVerifiedAdult lets only reliably verified adults through: the others go to
// QUEBEC_MINORS_VERIFY_URL, or get a 403.
type EnsureVerifiedAdult struct{}

func (EnsureVerifiedAdult) Handle(r *web.Request, next web.Next) *web.Response {
	p := From(r)
	var user *privacy.Subject
	if id := auth.ID(r); id != "" {
		user = &privacy.Subject{Kind: p.config.UserKind, ID: id}
	}
	adult, err := p.IsVerifiedAdult(r, user)
	if err != nil {
		return web.Fail(err)
	}
	if adult {
		return next(r)
	}
	if p.config.VerifyURL != "" && !r.WantsJSON() {
		return web.Redirect(p.config.VerifyURL)
	}
	return web.Abortf(http.StatusForbidden, "Age verification required.")
}

// ErrParentalConsentMissing fails quebec:minors when a user is listed.
var ErrParentalConsentMissing = errors.New("quebecminors: parental consent missing")

// Row is one user of the quebec:minors report.
type Row struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Age  *int   `json:"age"`
}

// MinorsCommand is quebec:minors [--json]: users under 14 without a verified person having parental
// authority. Fails when there are any.
type MinorsCommand struct{ json bool }

func (*MinorsCommand) Name() string { return "quebec:minors" }
func (*MinorsCommand) Description() string {
	return "List users under 14 without a verified person having parental authority (Quebec Law 25, ss. 4.1 and 14)"
}
func (c *MinorsCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&c.json, "json", false, "Print the report as JSON")
}
func (c *MinorsCommand) Run(ctx context.Context, out *console.Console) error {
	p := From(ctx)
	missing, err := p.MissingParentalConsent(ctx)
	if err != nil {
		return err
	}
	rows := []Row{}
	for _, s := range missing {
		age, err := p.Age(ctx, &s)
		if err != nil {
			return err
		}
		rows = append(rows, Row{Type: s.Kind, ID: s.ID, Age: age})
	}
	if c.json {
		b, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			return err
		}
		out.Line(string(b))
	} else {
		out.Linef("%d user(s) under the consent age (%d) without parental consent.", len(rows), p.config.ConsentAge)
		for _, row := range rows {
			out.Linef("  %s#%s age %d", row.Type, row.ID, *row.Age)
		}
	}
	if len(rows) > 0 {
		return ErrParentalConsentMissing
	}
	return nil
}

// Migrations creates quebec_age_assurances and quebec_guardian_links.
var Migrations = []db.Migration{{Name: "2026_12_07_999400_create_quebec_minors_tables", Run: func(ctx context.Context) error {
	return errors.Join(
		schema.Create(ctx, "quebec_age_assurances", func(t *schema.Blueprint) {
			t.ID()
			t.String("subject_type")
			t.String("subject_id")
			// The age at assured_at: never the document, selfie or birth date.
			t.Integer("age")
			t.String("method").Length(30)
			t.String("provider").Nullable()
			t.Timestamp("assured_at")
			t.Timestamp("expires_at").Nullable()
			t.Timestamps()
			t.Index("subject_type", "subject_id")
		}),
		schema.Create(ctx, "quebec_guardian_links", func(t *schema.Blueprint) {
			t.ID()
			t.String("minor_type")
			t.String("minor_id")
			t.String("guardian_type")
			t.String("guardian_id")
			t.String("relationship").Nullable()
			t.Timestamp("verified_at").Nullable()
			t.Timestamp("revoked_at").Nullable()
			t.Timestamps()
			t.Index("minor_type", "minor_id")
			t.Index("guardian_type", "guardian_id")
		}),
	)
}}}
