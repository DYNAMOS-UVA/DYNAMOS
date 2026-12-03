package main

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// didWebFixture serves a DID document for a did:web DID on a local test
// server. handler can replace the default answer.
type didWebFixture struct {
	did     string
	key     *ecdsa.PrivateKey
	calls   atomic.Int32
	handler http.HandlerFunc
	server  *httptest.Server
}

func newDIDWebFixture(t *testing.T) *didWebFixture {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	f := &didWebFixture{key: key}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if f.handler != nil {
			f.handler(w, r)
			return
		}
		json.NewEncoder(w).Encode(f.document(f.did))
	}))
	t.Cleanup(f.server.Close)
	host := strings.TrimPrefix(f.server.URL, "http://")
	f.did = "did:web:" + strings.ReplaceAll(host, ":", "%3A")

	oldScheme, oldHosts, oldClient := didWebScheme, didWebAllowedHosts, didHTTPClient
	t.Cleanup(func() { didWebScheme, didWebAllowedHosts, didHTTPClient = oldScheme, oldHosts, oldClient })
	didWebScheme = "http"
	didWebAllowedHosts = []string{host}
	didHTTPClient = newDIDHTTPClient(2 * time.Second)
	return f
}

func (f *didWebFixture) document(id string) map[string]any {
	return map[string]any{
		"id": id,
		"verificationMethod": []map[string]any{{
			"id": id + "#key-1",
			"publicKeyJwk": map[string]string{
				"kty": "EC", "crv": "P-256",
				"x": base64.RawURLEncoding.EncodeToString(f.key.X.FillBytes(make([]byte, 32))),
				"y": base64.RawURLEncoding.EncodeToString(f.key.Y.FillBytes(make([]byte, 32))),
			},
		}},
	}
}

func TestResolveDIDWeb_Valid(t *testing.T) {
	f := newDIDWebFixture(t)
	pub, err := resolveDIDWeb(f.did)
	require.NoError(t, err)
	assert.True(t, f.key.PublicKey.Equal(pub))
}

func TestResolveDIDWeb_Failures(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
		want    error
	}{
		{"404", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }, ErrDATInvalid},
		{"500", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, ErrDIDUnavailable},
		{"503", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, ErrDIDUnavailable},
		{"429", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, ErrDIDUnavailable},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
		}, ErrDATInvalid},
		{"not JSON", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) }, ErrDATInvalid},
		{"too large", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"id":"` + strings.Repeat("a", didDocumentMaxBytes) + `"}`))
		}, ErrDATInvalid},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newDIDWebFixture(t)
			f.handler = c.handler
			_, err := resolveDIDWeb(f.did)
			assert.ErrorIs(t, err, c.want)
			if c.want == ErrDIDUnavailable {
				assert.NotErrorIs(t, err, ErrDATInvalid)
			}
		})
	}
}

func TestResolveDIDWeb_DocumentForAnotherDID(t *testing.T) {
	f := newDIDWebFixture(t)
	f.handler = func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(f.document("did:web:someone-else.example"))
	}
	_, err := resolveDIDWeb(f.did)
	assert.ErrorIs(t, err, ErrDATInvalid)
}

func TestResolveDIDWeb_Timeout(t *testing.T) {
	f := newDIDWebFixture(t)
	didHTTPClient = newDIDHTTPClient(100 * time.Millisecond)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.handler = func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}
	start := time.Now()
	_, err := resolveDIDWeb(f.did)
	assert.ErrorIs(t, err, ErrDIDUnavailable)
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestResolveDIDWeb_HostDown(t *testing.T) {
	f := newDIDWebFixture(t)
	f.server.Close()
	_, err := resolveDIDWeb(f.did)
	assert.ErrorIs(t, err, ErrDIDUnavailable)
}

func TestResolveDIDWeb_HostNotAllowed(t *testing.T) {
	f := newDIDWebFixture(t)
	didWebAllowedHosts = []string{"other.example"}
	_, err := resolveDIDWeb(f.did)
	assert.ErrorIs(t, err, ErrDATInvalid)
	assert.Zero(t, f.calls.Load(), "a host that is not allowed must not be fetched")

	didWebAllowedHosts = nil
	_, err = resolveDIDWeb(f.did)
	assert.ErrorIs(t, err, ErrDATInvalid)
	assert.Zero(t, f.calls.Load())
}

func TestDIDHostAllowed(t *testing.T) {
	defer func(old []string) { didWebAllowedHosts = old }(didWebAllowedHosts)
	didWebAllowedHosts = []string{"localhost:9999", "*.dataspace.example", "identityhub.provider.svc.cluster.local:7083"}
	cases := map[string]bool{
		"localhost:9999":                              true,
		"LOCALHOST:9999":                              true,
		"localhost":                                   false,
		"localhost:9998":                              false,
		"a.dataspace.example":                         true,
		"a.b.dataspace.example":                       true,
		"dataspace.example":                           false,
		"a.dataspace.example:443":                     false,
		"evildataspace.example":                       false,
		"identityhub.provider.svc.cluster.local:7083": true,
	}
	for host, want := range cases {
		assert.Equal(t, want, didHostAllowed(host), host)
	}
}

func TestDIDWebHost(t *testing.T) {
	h, err := didWebHost("did:web:identityhub.provider.svc.cluster.local%3A7083:vu")
	require.NoError(t, err)
	assert.Equal(t, "identityhub.provider.svc.cluster.local:7083", h)
	for _, bad := range []string{"did:key:z6Mk", "did:web:", "did:web:a%2Fb", "did:web:user%40host", "did:web:%zz"} {
		_, err := didWebHost(bad)
		assert.ErrorIs(t, err, ErrDATInvalid, bad)
	}
}

func TestConfigureDIDWeb(t *testing.T) {
	defer func(h []string, d time.Duration, c *http.Client) {
		didWebAllowedHosts, didWebTimeout, didHTTPClient = h, d, c
	}(didWebAllowedHosts, didWebTimeout, didHTTPClient)
	t.Setenv("DID_WEB_ALLOWED_HOSTS", " LocalHost:9999 , ,*.Example.org")
	t.Setenv("DID_WEB_TIMEOUT", "2s")
	configureDIDWeb()
	assert.Equal(t, []string{"localhost:9999", "*.example.org"}, didWebAllowedHosts)
	assert.Equal(t, 2*time.Second, didWebTimeout)
	assert.Equal(t, 2*time.Second, didHTTPClient.Timeout)
}

// TestVerifyDAT_RealResolution runs a whole DAT check against a served DID
// document, and the outage path through the DSP error and the auth
// provider.
func TestVerifyDAT_RealResolution(t *testing.T) {
	f := newDIDWebFixture(t)
	original := datResolver
	datResolver = resolveDIDWeb
	t.Cleanup(func() { datResolver = original })

	tok, err := jwt.NewWithClaims(jwt.SigningMethodES256, validDATClaims(f.did)).SignedString(f.key)
	require.NoError(t, err)

	did, err := verifyDAT(tok)
	require.NoError(t, err)
	assert.Equal(t, f.did, did)

	f.handler = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }
	_, err = verifyDAT(tok)
	assert.ErrorIs(t, err, ErrDIDUnavailable)

	status, code, _ := participantAuthError(err)
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Equal(t, "identity-unavailable", code)

	_, err = datVerifier{}.Verify(context.Background(), tok)
	assert.ErrorIs(t, err, auth.ErrUnavailable)
}

func TestParticipantAuthError(t *testing.T) {
	for _, err := range []error{errMissingAuthorization, ErrDATInvalid} {
		status, code, _ := participantAuthError(err)
		assert.Equal(t, http.StatusUnauthorized, status)
		assert.Equal(t, "missing-authorization", code)
	}
}

// TestCatalogRequest_DIDUnavailableIs503 checks a real handler.
func TestCatalogRequest_DIDUnavailableIs503(t *testing.T) {
	original := datResolver
	datResolver = func(string) (crypto.PublicKey, error) { return nil, ErrDIDUnavailable }
	t.Cleanup(func() { datResolver = original })

	req := httptest.NewRequest(http.MethodPost, "/api/v1/catalog/request", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+testAuthHeader("did:web:down.example"))
	rec := httptest.NewRecorder()
	catalogRequestHandler(rec, req)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Contains(t, rec.Body.String(), "identity-unavailable")
}
