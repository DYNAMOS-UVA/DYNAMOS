package dat

import (
	"fmt"
	"slices"

	"github.com/golang-jwt/jwt/v5"
)

// checkClaims applies the claim rules of the package doc. A DAT is a
// bearer token, so a stolen one works for anyone until it expires. These
// rules keep that window short and make sure a token minted for another
// connector does not work here.
func checkClaims(cfg *Config, claims jwt.MapClaims) error {
	now := cfg.Now()

	exp, err := claims.GetExpirationTime()
	if err != nil {
		return fmt.Errorf("%w: bad exp claim", errInvalid)
	}
	if exp == nil {
		return fmt.Errorf("%w: missing exp claim", errInvalid)
	}
	if now.After(exp.Add(ClockLeeway)) {
		return fmt.Errorf("%w: token is expired", errInvalid)
	}
	if exp.Sub(now) > cfg.MaxLifetime+ClockLeeway {
		return fmt.Errorf("%w: token is valid for longer than %s", errInvalid, cfg.MaxLifetime)
	}

	iat, err := claims.GetIssuedAt()
	if err != nil {
		return fmt.Errorf("%w: bad iat claim", errInvalid)
	}
	if iat != nil {
		if iat.After(now.Add(ClockLeeway)) {
			return fmt.Errorf("%w: token is issued in the future", errInvalid)
		}
		if exp.Sub(iat.Time) > cfg.MaxLifetime {
			return fmt.Errorf("%w: token lifetime is longer than %s", errInvalid, cfg.MaxLifetime)
		}
	}

	aud, err := claims.GetAudience()
	if err != nil {
		return fmt.Errorf("%w: bad aud claim", errInvalid)
	}
	if len(cfg.Audiences) == 0 {
		return fmt.Errorf("%w: no DAT audience configured", errInvalid)
	}
	for _, a := range aud {
		if slices.Contains(cfg.Audiences, a) {
			return nil
		}
	}
	return fmt.Errorf("%w: token is not for this connector (aud)", errInvalid)
}
