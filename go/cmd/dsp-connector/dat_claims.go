package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// DAT claim rules. A DAT is a bearer token, so a stolen one works for
// anyone until it expires. These rules keep that window short and make
// sure a token minted for another connector does not work here:
//
//   - "exp" is required, and the token must not be expired.
//   - The token must not be valid for longer than datMaxLifetime: neither
//     from now ("exp" - now) nor in total ("exp" - "iat", when "iat" is
//     set). DAT_MAX_LIFETIME sets the limit (a Go duration, default 1h).
//   - "aud" must name this connector: one of the DIDs in DAT_AUDIENCE
//     (comma-separated). With an empty list every DAT is refused.
//
// checkDATClaims runs on the claims before the DID resolution, so a token
// that breaks a rule costs no outbound request.

// datAudiences are the DIDs of this connector. A DAT must have one of
// them in "aud".
var datAudiences []string

// datMaxLifetime is the longest time a DAT can be valid.
var datMaxLifetime = time.Hour

// datClockLeeway allows for clock skew between the token issuer and this
// connector.
const datClockLeeway = 30 * time.Second

// datNow is the clock of the DAT checks. Tests replace it.
var datNow = time.Now

// configureDATRules reads DAT_AUDIENCE and DAT_MAX_LIFETIME. A bad
// DAT_MAX_LIFETIME stops the process.
func configureDATRules() {
	datAudiences = splitCommaList(os.Getenv("DAT_AUDIENCE"))
	if len(datAudiences) == 0 {
		logger.Sugar().Infow("DAT_AUDIENCE is empty: every DAT is refused")
	}
	if v := os.Getenv("DAT_MAX_LIFETIME"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			logger.Sugar().Fatalf("DAT_MAX_LIFETIME must be a positive Go duration (for example 1h), got %q", v)
		}
		datMaxLifetime = d
	}
}

// checkDATClaims applies the rules above. Every failure wraps
// ErrDATInvalid.
func checkDATClaims(claims jwt.MapClaims) error {
	now := datNow()

	exp, err := claims.GetExpirationTime()
	if err != nil {
		return fmt.Errorf("%w: bad exp claim", ErrDATInvalid)
	}
	if exp == nil {
		return fmt.Errorf("%w: missing exp claim", ErrDATInvalid)
	}
	if now.After(exp.Add(datClockLeeway)) {
		return fmt.Errorf("%w: token is expired", ErrDATInvalid)
	}
	if exp.Sub(now) > datMaxLifetime+datClockLeeway {
		return fmt.Errorf("%w: token is valid for longer than %s", ErrDATInvalid, datMaxLifetime)
	}

	iat, err := claims.GetIssuedAt()
	if err != nil {
		return fmt.Errorf("%w: bad iat claim", ErrDATInvalid)
	}
	if iat != nil {
		if iat.After(now.Add(datClockLeeway)) {
			return fmt.Errorf("%w: token is issued in the future", ErrDATInvalid)
		}
		if exp.Sub(iat.Time) > datMaxLifetime {
			return fmt.Errorf("%w: token lifetime is longer than %s", ErrDATInvalid, datMaxLifetime)
		}
	}

	aud, err := claims.GetAudience()
	if err != nil {
		return fmt.Errorf("%w: bad aud claim", ErrDATInvalid)
	}
	if len(datAudiences) == 0 {
		return fmt.Errorf("%w: no DAT audience configured (DAT_AUDIENCE)", ErrDATInvalid)
	}
	for _, a := range aud {
		if slices.Contains(datAudiences, a) {
			return nil
		}
	}
	return fmt.Errorf("%w: token is not for this connector (aud)", ErrDATInvalid)
}

// splitCommaList splits a comma-separated setting. Empty items are
// dropped.
func splitCommaList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}
