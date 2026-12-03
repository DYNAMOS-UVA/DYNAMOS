// Package dat verifies Dataspace Protocol (DSP) participant tokens (DATs).
//
// A DAT is a JWT whose "iss" is the participant's DID. The verifier
// checks the claims, resolves the did:web DID to its DID document, checks
// the signature (ES256 or EdDSA) against the first verification key, and
// returns a participant Principal whose Subject is the DID.
//
// Claim rules (claims.go), checked before any DID resolution:
//   - "exp" is required and the token must not be expired.
//   - The token must not be valid for longer than MaxLifetime, from now
//     and from "iat" when it is set. An "iat" in the future is refused.
//   - "aud" must contain one of Audiences, the DIDs of this connector.
//
// did:web resolution (didweb.go) is limited to AllowedHosts, has a
// timeout, follows no redirects and reads at most 64 KiB. A DID host that
// cannot be reached, times out or answers 5xx or 429 gives
// auth.ErrUnavailable (503): the token may be valid. Every other failure
// gives auth.ErrInvalidCredentials (401). A token that is not a JWT, or
// whose "iss" is not a DID, gives auth.ErrUnsupportedToken, so auth.Any
// can try other providers without a DID fetch.
//
// Empty Audiences or AllowedHosts refuse every DAT (fail closed).
//
// The provider registers as "dat". Settings:
//
//	audience       comma-separated DIDs of this connector
//	allowed_hosts  comma-separated did:web hosts: "host", "host:port" or "*.example.com"
//	max_lifetime   Go duration, default 1h
//	timeout        Go duration of one DID document fetch, default 5s
//	scheme         "https" (default) or "http" for did:web URLs
package dat

import (
	"context"
	"crypto"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth"
	"github.com/golang-jwt/jwt/v5"
)

// ProviderName is the registry name of the DAT provider.
const ProviderName = "dat"

// Defaults of Config.
const (
	DefaultMaxLifetime = time.Hour
	DefaultTimeout     = 5 * time.Second
	DefaultScheme      = "https"
)

// ClockLeeway allows for clock skew between the token issuer and the
// verifier.
const ClockLeeway = 30 * time.Second

// errInvalid marks a token that is not acceptable; errUnavailable marks a
// DID document that cannot be fetched now. Verify maps them to the
// pkg/auth sentinels.
var (
	errInvalid     = errors.New("dat: invalid token")
	errUnavailable = errors.New("dat: DID document unavailable")
)

// Resolver returns the public key a DID signs with. The default resolves
// did:web over HTTP(S) with the limits above.
type Resolver func(ctx context.Context, did string) (crypto.PublicKey, error)

// Config configures a Verifier.
type Config struct {
	// Audiences are the DIDs of this connector. Empty refuses every DAT.
	Audiences []string
	// AllowedHosts are the did:web hosts the default resolver may fetch.
	// Empty refuses every DAT.
	AllowedHosts []string
	// MaxLifetime is the longest time a DAT can be valid. 0 means
	// DefaultMaxLifetime.
	MaxLifetime time.Duration
	// Timeout bounds one DID document fetch. 0 means DefaultTimeout.
	Timeout time.Duration
	// Scheme of did:web URLs. "" means DefaultScheme.
	Scheme string
	// Resolver replaces did:web resolution (tests, other DID methods).
	Resolver Resolver
	// HTTPClient replaces the client of the default resolver.
	HTTPClient *http.Client
	// Now is the clock. nil means time.Now.
	Now func() time.Time
}

// Verifier verifies DATs. It implements auth.Verifier.
type Verifier struct {
	cfg     Config
	resolve Resolver
}

var _ auth.Verifier = (*Verifier)(nil)

// New returns a Verifier for cfg.
func New(cfg Config) (*Verifier, error) {
	if cfg.MaxLifetime == 0 {
		cfg.MaxLifetime = DefaultMaxLifetime
	}
	if cfg.MaxLifetime < 0 {
		return nil, fmt.Errorf("%w: dat: max lifetime must be positive", auth.ErrProviderConfig)
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.Timeout < 0 {
		return nil, fmt.Errorf("%w: dat: timeout must be positive", auth.ErrProviderConfig)
	}
	if cfg.Scheme == "" {
		cfg.Scheme = DefaultScheme
	}
	if cfg.Scheme != "https" && cfg.Scheme != "http" {
		return nil, fmt.Errorf("%w: dat: scheme must be https or http", auth.ErrProviderConfig)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.Audiences = append([]string(nil), cfg.Audiences...)
	hosts := make([]string, 0, len(cfg.AllowedHosts))
	for _, h := range cfg.AllowedHosts {
		hosts = append(hosts, strings.ToLower(h))
	}
	cfg.AllowedHosts = hosts

	v := &Verifier{cfg: cfg, resolve: cfg.Resolver}
	if v.resolve == nil {
		client := cfg.HTTPClient
		if client == nil {
			client = newHTTPClient(cfg.Timeout)
		}
		v.resolve = didWebResolver{cfg: &v.cfg, client: client}.resolve
	}
	return v, nil
}

// Config returns the effective configuration (defaults applied).
func (v *Verifier) Config() Config { return v.cfg }

// Verify implements auth.Verifier.
func (v *Verifier) Verify(ctx context.Context, token string) (auth.Principal, error) {
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(token, claims); err != nil {
		return auth.Principal{}, fmt.Errorf("%w: not a JWT", auth.ErrUnsupportedToken)
	}
	did, _ := claims["iss"].(string)
	if !strings.HasPrefix(did, "did:") {
		return auth.Principal{}, fmt.Errorf("%w: issuer is not a DID", auth.ErrUnsupportedToken)
	}

	// Before the DID resolution: a token that breaks a claim rule costs
	// no outbound request.
	if err := checkClaims(&v.cfg, claims); err != nil {
		return auth.Principal{}, classify(err)
	}

	key, err := v.resolve(ctx, did)
	if err != nil {
		return auth.Principal{}, classify(err)
	}

	parsed, err := jwt.Parse(token, func(*jwt.Token) (interface{}, error) { return key, nil },
		jwt.WithValidMethods([]string{"ES256", "EdDSA"}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(ClockLeeway),
		jwt.WithTimeFunc(v.cfg.Now))
	if err != nil || !parsed.Valid {
		return auth.Principal{}, fmt.Errorf("%w: dat: signature verification failed: %v", auth.ErrInvalidCredentials, err)
	}

	p := auth.Principal{
		Subject:  did,
		Issuer:   did,
		Kind:     auth.KindParticipant,
		Provider: ProviderName,
	}
	if aud, err := claims.GetAudience(); err == nil {
		p.Audience = aud
	}
	if exp, err := claims.GetExpirationTime(); err == nil && exp != nil {
		p.ExpiresAt = exp.Time
	}
	return p, nil
}

// classify maps the package errors to the pkg/auth sentinels.
func classify(err error) error {
	switch {
	case errors.Is(err, errUnavailable):
		return fmt.Errorf("%w: %v", auth.ErrUnavailable, err)
	case errors.Is(err, auth.ErrUnavailable), errors.Is(err, auth.ErrInvalidCredentials):
		return err
	default:
		return fmt.Errorf("%w: %v", auth.ErrInvalidCredentials, err)
	}
}

func init() {
	auth.Register(ProviderName, func(s auth.Settings) (auth.Verifier, error) {
		maxLifetime, err := s.Duration("max_lifetime", DefaultMaxLifetime)
		if err != nil {
			return nil, err
		}
		timeout, err := s.Duration("timeout", DefaultTimeout)
		if err != nil {
			return nil, err
		}
		if maxLifetime == 0 || timeout == 0 {
			return nil, fmt.Errorf("%w: dat: max_lifetime and timeout must be positive", auth.ErrProviderConfig)
		}
		return New(Config{
			Audiences:    s.List("audience"),
			AllowedHosts: s.List("allowed_hosts"),
			MaxLifetime:  maxLifetime,
			Timeout:      timeout,
			Scheme:       strings.TrimSpace(s.Get("scheme")),
		})
	})
}
