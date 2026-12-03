package main

import (
	"context"
	"crypto"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dspRoutePaths has one concrete path for each DSP route of newMux.
var dspRoutePaths = []string{
	"/api/v1/catalog/request",
	"/api/v1/catalog/datasets/d1",
	"/api/v1/negotiations/request",
	"/api/v1/negotiations/initiate",
	"/api/v1/negotiations/p1",
	"/api/v1/negotiations/p1/request",
	"/api/v1/negotiations/p1/events",
	"/api/v1/negotiations/p1/agreement/verification",
	"/api/v1/negotiations/p1/termination",
	"/api/v1/callback/negotiations/c1/offers",
	"/api/v1/callback/negotiations/c1/agreement",
	"/api/v1/callback/negotiations/c1/events",
	"/api/v1/callback/negotiations/c1/termination",
	"/api/v1/callback/negotiations/c1",
	"/api/v1/callback/transfers/c1/start",
	"/api/v1/callback/transfers/c1/completion",
	"/api/v1/callback/transfers/c1/suspension",
	"/api/v1/callback/transfers/c1/termination",
	"/api/v1/callback/transfers/c1",
	"/api/v1/transfers/request",
	"/api/v1/transfers/initiate",
	"/api/v1/transfers/p1",
	"/api/v1/transfers/p1/start",
	"/api/v1/transfers/p1/completion",
	"/api/v1/transfers/p1/termination",
	"/api/v1/transfers/p1/suspension",
	"/api/v1/transfers/p1/result",
}

func serveMux(method, path, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	newMux().ServeHTTP(rec, req)
	return rec
}

// TestEveryDSPRouteNeedsADAT (issue #107): every DSP route of newMux is
// behind dspAuth. Only /health and the version endpoints are open.
func TestEveryDSPRouteNeedsADAT(t *testing.T) {
	for _, path := range dspRoutePaths {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for _, authz := range []string{"", "Bearer not-a-jwt", testAuthHeader("did:web:jorrit.example") + "x"} {
				rec := serveMux(method, path, authz)
				assert.Equal(t, http.StatusUnauthorized, rec.Code, "%s %s with %q", method, path, authz)
				assert.Contains(t, rec.Body.String(), "missing-authorization", "%s %s", method, path)
			}
		}
	}
	for _, path := range []string{"/health", "/.well-known/dspace-version", "/api/v1/.well-known/dspace-version"} {
		assert.Equal(t, http.StatusOK, serveMux(http.MethodGet, path, "").Code, path)
	}
}

// TestDSPAuth_ErrorShapes: the 401 body has the shape and the pid of the
// endpoint family. A raw token (no "Bearer") goes through a cloned request,
// which must keep the path values.
func TestDSPAuth_ErrorShapes(t *testing.T) {
	cases := map[string]string{
		"/api/v1/negotiations/urn:p:1/request":          `"providerPid":"urn:p:1"`,
		"/api/v1/callback/negotiations/urn:c:1/offers":  `"consumerPid":"urn:c:1"`,
		"/api/v1/transfers/urn:p:2/start":               `"providerPid":"urn:p:2"`,
		"/api/v1/callback/transfers/urn:c:2/completion": `"consumerPid":"urn:c:2"`,
		"/api/v1/catalog/request":                       `"CatalogError"`,
	}
	for path, want := range cases {
		for _, authz := range []string{"", "not-a-jwt"} {
			rec := serveMux(http.MethodPost, path, authz)
			assert.Equal(t, http.StatusUnauthorized, rec.Code, path)
			assert.Contains(t, rec.Body.String(), want, "%s with %q", path, authz)
		}
	}
}

func TestDSPAuth_AcceptsRawAndBearerTokens(t *testing.T) {
	startFixtureCatalogService(t)
	tok := testAuthHeader("did:web:jorrit.example")
	for _, authz := range []string{tok, "Bearer " + tok, "bearer " + tok} {
		rec := serveMux(http.MethodPost, "/api/v1/catalog/request", authz)
		assert.Equal(t, http.StatusOK, rec.Code, authz[:10])
	}
}

// TestDSPAuth_DIDOutageIs503 (issue #106): a DID host that is down gives
// 503 identity-unavailable on the DSP endpoints.
func TestDSPAuth_DIDOutageIs503(t *testing.T) {
	withTestResolver(t, func(string) (crypto.PublicKey, error) {
		return nil, fmt.Errorf("%w: DID host down", auth.ErrUnavailable)
	})
	rec := serveMux(http.MethodPost, "/api/v1/catalog/request", testAuthHeader("did:web:down.example"))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), "identity-unavailable")
}

func TestDSPAuth_NoVerifierRefusesAll(t *testing.T) {
	old := dspVerifier
	dspVerifier = nil
	t.Cleanup(func() { dspVerifier = old })
	rec := serveMux(http.MethodPost, "/api/v1/catalog/request", testAuthHeader("did:web:jorrit.example"))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestParticipantFrom(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	_, ok := participantFrom(r)
	assert.False(t, ok, "no principal")

	for _, p := range []auth.Principal{{Subject: "did:web:x", Kind: auth.KindUser}, {Kind: auth.KindParticipant}} {
		_, ok = participantFrom(r.WithContext(auth.WithPrincipal(context.Background(), p)))
		assert.False(t, ok, "%+v", p)
	}

	did, ok := participantFrom(r.WithContext(auth.WithPrincipal(context.Background(), auth.Principal{Subject: "did:web:x", Kind: auth.KindParticipant})))
	require.True(t, ok)
	assert.Equal(t, "did:web:x", did)
}

func TestConfigureDSPAuth(t *testing.T) {
	old := dspVerifier
	t.Cleanup(func() { dspVerifier = old })
	t.Setenv("DAT_AUDIENCE", "did:web:a")
	t.Setenv("DAT_MAX_LIFETIME", "15m")
	t.Setenv("DID_WEB_ALLOWED_HOSTS", "localhost:9999")
	t.Setenv("DID_WEB_TIMEOUT", "2s")
	configureDSPAuth()
	require.NotNil(t, dspVerifier)
	assert.NotSame(t, old, dspVerifier)
}
