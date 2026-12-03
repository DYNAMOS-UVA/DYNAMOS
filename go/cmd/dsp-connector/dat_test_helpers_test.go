package main

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"os"
	"testing"
	"time"

	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth/dat"
	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth/jwtauth"
	"github.com/golang-jwt/jwt/v5"
)

// Shared DAT test fixtures. The handler tests only care that a given
// identity (a DID) is or is not the verified participant, not about DAT
// verification itself (pkg/auth/dat owns that). So TestMain builds a real
// dat verifier whose DID resolution returns one fixture key for every DID
// (testResolver), and testAuthHeader mints a real signed DAT for whatever
// DID a test needs as its "iss".

var testFixtureKey *ecdsa.PrivateKey

const testInternalIssuerName = "dynamos-dsp-connector"

var testInternalIssuer *jwtauth.Issuer

// testResolver resolves every DID to testFixtureKey. A test can replace it
// (see withTestResolver).
var testResolver = func(did string) (crypto.PublicKey, error) {
	return &testFixtureKey.PublicKey, nil
}

func withTestResolver(t *testing.T, r func(did string) (crypto.PublicKey, error)) {
	t.Helper()
	old := testResolver
	testResolver = r
	t.Cleanup(func() { testResolver = old })
}

// testConnectorDID is this connector's DID in the tests (DAT_AUDIENCE).
const testConnectorDID = "did:web:dynamos.test:vu"

// validDATClaims returns claims that pass checkDATClaims: issued now,
// valid for 5 minutes, for testConnectorDID.
func validDATClaims(iss string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"iss": iss,
		"aud": testConnectorDID,
		"iat": now.Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
	}
}

func TestMain(m *testing.M) {
	var err error
	testFixtureKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	// The DSP handlers run behind dspAuth with a real dat verifier. Only
	// the DID resolution is a fixture (testResolver).
	dspVerifier, err = dat.New(dat.Config{
		Audiences: []string{testConnectorDID},
		Resolver: func(_ context.Context, did string) (crypto.PublicKey, error) {
			return testResolver(did)
		},
	})
	if err != nil {
		panic(err)
	}
	// The internal clients need an issuer, as a configured deployment has.
	internalKey, err := jwtauth.GenerateKey()
	if err != nil {
		panic(err)
	}
	testInternalIssuer, err = jwtauth.NewIssuer(testInternalIssuerName, internalKey)
	if err != nil {
		panic(err)
	}
	internalTokenIssuer = testInternalIssuer
	os.Exit(m.Run())
}

// testAuthHeader mints a real, verifiable DAT asserting the given identity
// as its holder DID - the Authorization header value every fixture-based
// handler test needs now that participantFromRequest performs real
// verification (issue #56) instead of trusting a raw string. The identity
// is whatever the verified participant should be - a real DID in
// production, but these unit tests don't care about DID shape, only that
// participantFromRequest's return value matches what was asserted.
func testAuthHeader(identity string) string {
	dat := jwt.NewWithClaims(jwt.SigningMethodES256, validDATClaims(identity))
	signed, err := dat.SignedString(testFixtureKey)
	if err != nil {
		panic(err)
	}
	return signed
}
