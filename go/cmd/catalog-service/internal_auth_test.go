package main

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/api"
	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth"
	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth/jwtauth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testConnectorIssuerName = "dynamos-dsp-connector"

func newTestCatalogServer(t *testing.T) (http.Handler, *jwtauth.Issuer) {
	t.Helper()
	key, err := jwtauth.GenerateKey()
	require.NoError(t, err)
	iss, err := jwtauth.NewIssuer(testConnectorIssuerName, key)
	require.NoError(t, err)
	v, err := jwtauth.NewVerifier(testConnectorIssuerName, []ed25519.PublicKey{iss.PublicKey()}, []string{"catalog-service"})
	require.NoError(t, err)
	return newServer(v), iss
}

func mintCatalogToken(t *testing.T, iss *jwtauth.Issuer, kind auth.Kind, aud string, scopes ...string) string {
	t.Helper()
	tok, err := iss.Issue(context.Background(),
		auth.Principal{Subject: "caller", Kind: kind},
		auth.Grant{Audience: []string{aud}, Scopes: scopes, TTL: time.Minute})
	require.NoError(t, err)
	return tok.Value
}

// serveCatalog sends a GET without the participant query parameter. A
// request that passes the auth rule stops at that check (400) before etcd,
// so the test needs no etcd.
func serveCatalog(h http.Handler, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCatalogInternalAuth_HealthIsOpen(t *testing.T) {
	h, _ := newTestCatalogServer(t)
	assert.Equal(t, http.StatusOK, serveCatalog(h, "/health", "").Code)
}

func TestCatalogInternalAuth_AcceptsServiceToken(t *testing.T) {
	h, iss := newTestCatalogServer(t)
	tok := mintCatalogToken(t, iss, auth.KindService, "catalog-service", api.CatalogServiceScope)
	for _, path := range []string{"/internal/v1/catalog", "/internal/v1/catalog/datasets/urn:dynamos:dataset:VU:x"} {
		rec := serveCatalog(h, path, tok)
		assert.Equal(t, http.StatusBadRequest, rec.Code, path)
		assert.Contains(t, rec.Body.String(), "missing-participant", "%s: the handler must answer", path)
	}
}

func TestCatalogInternalAuth_RejectsBadCallers(t *testing.T) {
	h, iss := newTestCatalogServer(t)
	key, err := jwtauth.GenerateKey()
	require.NoError(t, err)
	untrusted, err := jwtauth.NewIssuer(testConnectorIssuerName, key)
	require.NoError(t, err)

	cases := []struct {
		name  string
		token string
		want  int
	}{
		{"no token", "", http.StatusUnauthorized},
		{"untrusted key", mintCatalogToken(t, untrusted, auth.KindService, "catalog-service", api.CatalogServiceScope), http.StatusUnauthorized},
		{"negotiation-service audience", mintCatalogToken(t, iss, auth.KindService, "negotiation-service", api.CatalogServiceScope), http.StatusUnauthorized},
		{"negotiation scope only", mintCatalogToken(t, iss, auth.KindService, "catalog-service", api.NegotiationServiceScope), http.StatusForbidden},
		{"user kind", mintCatalogToken(t, iss, auth.KindUser, "catalog-service", api.CatalogServiceScope), http.StatusForbidden},
		{"participant kind", mintCatalogToken(t, iss, auth.KindParticipant, "catalog-service", api.CatalogServiceScope), http.StatusForbidden},
	}
	paths := []string{
		"/internal/v1/catalog?participant=did:web:x",
		"/internal/v1/catalog/datasets/urn:dynamos:dataset:VU:x?participant=did:web:x",
		"/no/such/route",
	}
	for _, c := range cases {
		for _, p := range paths {
			rec := serveCatalog(h, p, c.token)
			assert.Equal(t, c.want, rec.Code, "%s: %s", c.name, p)
		}
	}
}
