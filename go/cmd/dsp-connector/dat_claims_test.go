package main

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signedDAT signs claims with a fresh key and returns the token. The
// resolver knows the key and counts its calls.
func signedDAT(t *testing.T, claims jwt.MapClaims) (string, *int) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	calls := 0
	original := datResolver
	datResolver = func(string) (crypto.PublicKey, error) {
		calls++
		return &priv.PublicKey, nil
	}
	t.Cleanup(func() { datResolver = original })
	tok, err := jwt.NewWithClaims(jwt.SigningMethodES256, claims).SignedString(priv)
	require.NoError(t, err)
	return tok, &calls
}

func TestVerifyDAT_ClaimRules(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name   string
		change func(c jwt.MapClaims)
		ok     bool
	}{
		{"valid", func(c jwt.MapClaims) {}, true},
		{"aud as list with this connector", func(c jwt.MapClaims) { c["aud"] = []string{"did:web:other", testConnectorDID} }, true},
		{"no iat", func(c jwt.MapClaims) { delete(c, "iat") }, true},
		{"lifetime at the limit", func(c jwt.MapClaims) { c["exp"] = now.Add(time.Hour).Unix() }, true},
		{"missing exp", func(c jwt.MapClaims) { delete(c, "exp") }, false},
		{"expired", func(c jwt.MapClaims) {
			c["iat"] = now.Add(-10 * time.Minute).Unix()
			c["exp"] = now.Add(-2 * time.Minute).Unix()
		}, false},
		{"valid for too long from now", func(c jwt.MapClaims) { delete(c, "iat"); c["exp"] = now.Add(2 * time.Hour).Unix() }, false},
		{"total lifetime too long", func(c jwt.MapClaims) {
			c["iat"] = now.Add(-50 * time.Minute).Unix()
			c["exp"] = now.Add(30 * time.Minute).Unix()
		}, false},
		{"issued in the future", func(c jwt.MapClaims) { c["iat"] = now.Add(5 * time.Minute).Unix() }, false},
		{"missing aud", func(c jwt.MapClaims) { delete(c, "aud") }, false},
		{"other connector", func(c jwt.MapClaims) { c["aud"] = "did:web:other" }, false},
		{"bad exp type", func(c jwt.MapClaims) { c["exp"] = "tomorrow" }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			claims := validDATClaims(testHolderDID)
			c.change(claims)
			tok, calls := signedDAT(t, claims)

			did, err := verifyDAT(tok)
			if c.ok {
				require.NoError(t, err)
				assert.Equal(t, testHolderDID, did)
				return
			}
			assert.ErrorIs(t, err, ErrDATInvalid)
			assert.Zero(t, *calls, "a token that breaks a claim rule must not cause a DID resolution")
		})
	}
}

func TestVerifyDAT_NoAudienceConfigured(t *testing.T) {
	defer func(old []string) { datAudiences = old }(datAudiences)
	datAudiences = nil

	tok, calls := signedDAT(t, validDATClaims(testHolderDID))
	_, err := verifyDAT(tok)
	assert.ErrorIs(t, err, ErrDATInvalid)
	assert.Zero(t, *calls)
}

func TestVerifyDAT_ShorterMaxLifetime(t *testing.T) {
	defer func(old time.Duration) { datMaxLifetime = old }(datMaxLifetime)
	datMaxLifetime = 2 * time.Minute

	tok, _ := signedDAT(t, validDATClaims(testHolderDID)) // 5 minutes
	_, err := verifyDAT(tok)
	assert.ErrorIs(t, err, ErrDATInvalid)
}

func TestConfigureDATRules(t *testing.T) {
	defer func(a []string, l time.Duration) { datAudiences, datMaxLifetime = a, l }(datAudiences, datMaxLifetime)

	t.Setenv("DAT_AUDIENCE", " did:web:a , ,did:web:b")
	t.Setenv("DAT_MAX_LIFETIME", "15m")
	configureDATRules()
	assert.Equal(t, []string{"did:web:a", "did:web:b"}, datAudiences)
	assert.Equal(t, 15*time.Minute, datMaxLifetime)

	t.Setenv("DAT_AUDIENCE", "")
	configureDATRules()
	assert.Empty(t, datAudiences)
}

func TestCheckDATClaims_ErrorsWrapErrDATInvalid(t *testing.T) {
	err := checkDATClaims(jwt.MapClaims{})
	assert.True(t, errors.Is(err, ErrDATInvalid))
}
