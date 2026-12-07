![Laravel Go Quebec Minors](banners/laravel-go-quebec-minors.png)

# Laravel Go Quebec Minors

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-quebec-minors?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-quebec-minors/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-quebec-minors/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-quebec-minors/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-quebec-minors?style=flat-square)](LICENSE.md)

Quebec Law 25 minors for [Laravel for Go](https://go.laravel.com): keep the age from age checks that expire (never the document or birth date), require the consent of the person having parental authority or the tutor under 14 (ss. 4.1 and 14) through a verified guardian link, treat users with no age result as minors when the service is likely used by them, keep profiling technology off for anyone but reliably verified adults (s. 8.1), and guard routes with `EnsureVerifiedAdult`.

Go port of [jeffersongoncalves/laravel-quebec-minors](https://github.com/jeffersongoncalves/laravel-quebec-minors).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.
>
> This module gives you tooling. It does not make you compliant on its own.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-quebec-minors
```

```go
import "github.com/jeffersongoncalves/laravel-go-quebec-minors"

laravel.Options{
	Packages: []laravel.Package{quebecminors.New()}, // 2 tables + quebec:minors
}

route.Get("/adult-content", show).Middleware(quebecminors.EnsureVerifiedAdult{})
```

| Env | Default | |
|---|---|---|
| `QUEBEC_MINORS_CONSENT_AGE` | `14` | Under it, the person having parental authority or the tutor consents (ss. 4.1 and 14) |
| `QUEBEC_MINORS_LIKELY_ACCESS` | `true` | Service likely used by minors: unknown ages count as minors |
| `QUEBEC_MINORS_VERIFY_URL` | | Where `EnsureVerifiedAdult` sends the others (empty: 403) |

Reliable methods (OS and store signals, document, facial estimation, verifiable credential; never self-declaration) and how long each result is valid (30 days for signals, a year for the rest) are in `quebecminors.Config`. The middleware finds the user with `auth.ID` as a `privacy.Subject` of kind `UserKind` (`User`).

## Usage

```go
minors := quebecminors.From(r)
ana := privacy.NewSubject("User", user.ID)

minors.Assure(r, ana, 13, quebecminors.Document, "idnow")  // the age, never the document
minors.Age(r, &ana)                  // 13 (reliable results win, the youngest counts)
minors.TreatAsMinor(r, &ana)
minors.NeedsParentalConsent(r, ana)  // under 14 without a verified guardian
minors.CanConsent(r, &ana)
minors.AllowsProfiling(r, &ana)      // only reliably verified adults (s. 8.1)

link, _ := quebecminors.Link(r, ana, mom, "mother", false)
quebecminors.VerifyLink(r, &link)
quebecminors.Guardians(r, ana)
minors.MissingParentalConsent(r)
```

```bash
your-app quebec:minors [--json]   # users under 14 without parental consent; fails when any
```

Errors come back as `error` (an age outside 0 to 130, query errors). Differences from the PHP package: no Blade directive; subjects are `privacy.Subject` values, not models.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
