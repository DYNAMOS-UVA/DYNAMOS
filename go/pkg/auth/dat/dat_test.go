package dat

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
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

const (
	testConnectorDID = "did:web:dynamos.test:vu"
	testHolderDID    = "did:web:identityhub.consumer.svc.cluster.local%3A7083:alice"
)

func validClaims(iss string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{"iss": iss, "aud": testConnectorDID, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix()}
}

func sign(t *testing.T, method jwt.SigningMethod, key crypto.PrivateKey, claims jwt.MapClaims) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(method, claims).SignedString(key)
	require.NoError(t, err)
	return tok
}

// fixedResolver knows one DID and counts its calls.
func fixedResolver(did string, pub crypto.PublicKey, calls *atomic.Int32) Resolver {
	return func(_ context.Context, got string) (crypto.PublicKey, error) {
		calls.Add(1)
		if got != did {
			return nil, errInvalid
		}
		return pub, nil
	}
}

func newVerifier(t *testing.T, cfg Config) *Verifier {
	t.Helper()
	if cfg.Audiences == nil {
		cfg.Audiences = []string{testConnectorDID}
	}
	v, err := New(cfg)
	require.NoError(t, err)
	return v
}

func TestVerify_ES256AndEdDSA(t *testing.T) {
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	for name, c := range map[string]struct {
		method jwt.SigningMethod
		priv   crypto.PrivateKey
		pub    crypto.PublicKey
	}{
		"ES256": {jwt.SigningMethodES256, ec, &ec.PublicKey},
		"EdDSA": {jwt.SigningMethodEdDSA, edPriv, edPub},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			v := newVerifier(t, Config{Resolver: fixedResolver(testHolderDID, c.pub, &calls)})
			p, err := v.Verify(context.Background(), sign(t, c.method, c.priv, validClaims(testHolderDID)))
			require.NoError(t, err)
			assert.Equal(t, testHolderDID, p.Subject)
			assert.Equal(t, testHolderDID, p.Issuer)
			assert.Equal(t, auth.KindParticipant, p.Kind)
			assert.Equal(t, ProviderName, p.Provider)
			assert.Equal(t, []string{testConnectorDID}, p.Audience)
			assert.False(t, p.ExpiresAt.IsZero())
		})
	}
}

func TestVerify_Failures(t *testing.T) {
	signer, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var calls atomic.Int32

	t.Run("wrong key", func(t *testing.T) {
		v := newVerifier(t, Config{Resolver: fixedResolver(testHolderDID, &other.PublicKey, &calls)})
		_, err := v.Verify(context.Background(), sign(t, jwt.SigningMethodES256, signer, validClaims(testHolderDID)))
		assert.ErrorIs(t, err, auth.ErrInvalidCredentials)
	})
	t.Run("unknown DID", func(t *testing.T) {
		v := newVerifier(t, Config{Resolver: fixedResolver(testHolderDID, &signer.PublicKey, &calls)})
		_, err := v.Verify(context.Background(), sign(t, jwt.SigningMethodES256, signer, validClaims("did:web:unknown.example.com")))
		assert.ErrorIs(t, err, auth.ErrInvalidCredentials)
	})
	t.Run("HS256 is refused", func(t *testing.T) {
		v := newVerifier(t, Config{Resolver: func(context.Context, string) (crypto.PublicKey, error) { return []byte("k"), nil }})
		_, err := v.Verify(context.Background(), sign(t, jwt.SigningMethodHS256, []byte("k"), validClaims(testHolderDID)))
		assert.ErrorIs(t, err, auth.ErrInvalidCredentials)
	})
	t.Run("not a JWT or not a DID issuer is unsupported", func(t *testing.T) {
		v := newVerifier(t, Config{Resolver: fixedResolver(testHolderDID, &signer.PublicKey, &calls)})
		_, err := v.Verify(context.Background(), "opaque")
		assert.ErrorIs(t, err, auth.ErrUnsupportedToken)
		claims := validClaims("policy-enforcer")
		_, err = v.Verify(context.Background(), sign(t, jwt.SigningMethodES256, signer, claims))
		assert.ErrorIs(t, err, auth.ErrUnsupportedToken)
		delete(claims, "iss")
		_, err = v.Verify(context.Background(), sign(t, jwt.SigningMethodES256, signer, claims))
		assert.ErrorIs(t, err, auth.ErrUnsupportedToken)
	})
}

func TestVerify_ClaimRules(t *testing.T) {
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
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls atomic.Int32
			v := newVerifier(t, Config{Resolver: fixedResolver(testHolderDID, &key.PublicKey, &calls)})
			claims := validClaims(testHolderDID)
			c.change(claims)
			p, err := v.Verify(context.Background(), sign(t, jwt.SigningMethodES256, key, claims))
			if c.ok {
				require.NoError(t, err)
				assert.Equal(t, testHolderDID, p.Subject)
				return
			}
			assert.ErrorIs(t, err, auth.ErrInvalidCredentials)
			assert.Zero(t, calls.Load(), "a token that breaks a claim rule must not cause a DID resolution")
		})
	}
}

func TestVerify_NoAudienceAndShortLifetime(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var calls atomic.Int32
	tok := sign(t, jwt.SigningMethodES256, key, validClaims(testHolderDID)) // 5 minutes

	v := newVerifier(t, Config{Audiences: []string{}, Resolver: fixedResolver(testHolderDID, &key.PublicKey, &calls)})
	_, err := v.Verify(context.Background(), tok)
	assert.ErrorIs(t, err, auth.ErrInvalidCredentials)

	v = newVerifier(t, Config{MaxLifetime: 2 * time.Minute, Resolver: fixedResolver(testHolderDID, &key.PublicKey, &calls)})
	_, err = v.Verify(context.Background(), tok)
	assert.ErrorIs(t, err, auth.ErrInvalidCredentials)
	assert.Zero(t, calls.Load())
}

// TestVerify_ResolverOutageIsUnavailable (issue #106): a DID host that is
// down gives auth.ErrUnavailable (503), not auth.ErrInvalidCredentials.
func TestVerify_ResolverOutageIsUnavailable(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tok := sign(t, jwt.SigningMethodES256, key, validClaims(testHolderDID))

	v := newVerifier(t, Config{Resolver: func(context.Context, string) (crypto.PublicKey, error) { return nil, errUnavailable }})
	_, err := v.Verify(context.Background(), tok)
	assert.ErrorIs(t, err, auth.ErrUnavailable)
	assert.NotErrorIs(t, err, auth.ErrInvalidCredentials)
	assert.Equal(t, http.StatusServiceUnavailable, auth.StatusCode(err))

	v = newVerifier(t, Config{Resolver: func(context.Context, string) (crypto.PublicKey, error) { return nil, errInvalid }})
	_, err = v.Verify(context.Background(), tok)
	assert.Equal(t, http.StatusUnauthorized, auth.StatusCode(err))
}

// --- did:web resolution against a real local server ---

type didServer struct {
	did     string
	host    string
	key     *ecdsa.PrivateKey
	calls   atomic.Int32
	handler http.HandlerFunc
	server  *httptest.Server
}

func newDIDServer(t *testing.T) *didServer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	d := &didServer{key: key}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.calls.Add(1)
		if d.handler != nil {
			d.handler(w, r)
			return
		}
		json.NewEncoder(w).Encode(d.document(d.did))
	}))
	t.Cleanup(d.server.Close)
	d.host = strings.TrimPrefix(d.server.URL, "http://")
	d.did = "did:web:" + strings.ReplaceAll(d.host, ":", "%3A")
	return d
}

func (d *didServer) document(id string) map[string]any {
	return map[string]any{
		"id": id,
		"verificationMethod": []map[string]any{{
			"id": id + "#key-1",
			"publicKeyJwk": map[string]string{
				"kty": "EC", "crv": "P-256",
				"x": base64.RawURLEncoding.EncodeToString(d.key.X.FillBytes(make([]byte, 32))),
				"y": base64.RawURLEncoding.EncodeToString(d.key.Y.FillBytes(make([]byte, 32))),
			},
		}},
	}
}

func (d *didServer) verifier(t *testing.T, timeout time.Duration) *Verifier {
	return newVerifier(t, Config{Scheme: "http", AllowedHosts: []string{d.host}, Timeout: timeout})
}

func (d *didServer) token(t *testing.T) string {
	return sign(t, jwt.SigningMethodES256, d.key, validClaims(d.did))
}

func TestDIDWeb_Valid(t *testing.T) {
	d := newDIDServer(t)
	p, err := d.verifier(t, 2*time.Second).Verify(context.Background(), d.token(t))
	require.NoError(t, err)
	assert.Equal(t, d.did, p.Subject)
}

func TestDIDWeb_Failures(t *testing.T) {
	cases := []struct {
		name    string
		handler func(d *didServer) http.HandlerFunc
		want    error
	}{
		{"404", func(*didServer) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }
		}, auth.ErrInvalidCredentials},
		{"500", func(*didServer) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
		}, auth.ErrUnavailable},
		{"503", func(*didServer) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }
		}, auth.ErrUnavailable},
		{"429", func(*didServer) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }
		}, auth.ErrUnavailable},
		{"redirect", func(*didServer) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "http://169.254.169.254/latest/meta-data", http.StatusFound)
			}
		}, auth.ErrInvalidCredentials},
		{"not JSON", func(*didServer) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) }
		}, auth.ErrInvalidCredentials},
		{"too large", func(*didServer) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`{"id":"` + strings.Repeat("a", MaxDocumentBytes) + `"}`))
			}
		}, auth.ErrInvalidCredentials},
		{"document for another DID", func(d *didServer) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(d.document("did:web:someone-else.example"))
			}
		}, auth.ErrInvalidCredentials},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := newDIDServer(t)
			d.handler = c.handler(d)
			_, err := d.verifier(t, 2*time.Second).Verify(context.Background(), d.token(t))
			assert.ErrorIs(t, err, c.want)
			if errors.Is(c.want, auth.ErrUnavailable) {
				assert.NotErrorIs(t, err, auth.ErrInvalidCredentials)
			}
		})
	}
}

func TestDIDWeb_Timeout(t *testing.T) {
	d := newDIDServer(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	d.handler = func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}
	start := time.Now()
	_, err := d.verifier(t, 100*time.Millisecond).Verify(context.Background(), d.token(t))
	assert.ErrorIs(t, err, auth.ErrUnavailable)
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestDIDWeb_HostDown(t *testing.T) {
	d := newDIDServer(t)
	tok := d.token(t)
	d.server.Close()
	_, err := d.verifier(t, 2*time.Second).Verify(context.Background(), tok)
	assert.ErrorIs(t, err, auth.ErrUnavailable)
}

func TestDIDWeb_HostNotAllowed(t *testing.T) {
	d := newDIDServer(t)
	for _, hosts := range [][]string{{"other.example"}, nil} {
		v := newVerifier(t, Config{Scheme: "http", AllowedHosts: hosts})
		_, err := v.Verify(context.Background(), d.token(t))
		assert.ErrorIs(t, err, auth.ErrInvalidCredentials)
	}
	assert.Zero(t, d.calls.Load(), "a host that is not allowed must not be fetched")
}

func TestHostAllowed(t *testing.T) {
	allowed := []string{"localhost:9999", "*.dataspace.example", "identityhub.provider.svc.cluster.local:7083"}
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
		assert.Equal(t, want, hostAllowed(allowed, host), host)
	}
}

func TestDocumentURL(t *testing.T) {
	cases := map[string]string{
		"did:web:identityhub.consumer.svc.cluster.local%3A7083:consumer": "https://identityhub.consumer.svc.cluster.local:7083/consumer/did.json",
		"did:web:example.com":            "https://example.com/.well-known/did.json",
		"did:web:example.com:user:alice": "https://example.com/user/alice/did.json",
	}
	for did, want := range cases {
		got, _, err := documentURL("https", did)
		require.NoError(t, err, did)
		assert.Equal(t, want, got, did)
	}
	_, host, err := documentURL("https", "did:web:identityhub.provider.svc.cluster.local%3A7083:vu")
	require.NoError(t, err)
	assert.Equal(t, "identityhub.provider.svc.cluster.local:7083", host)
	for _, bad := range []string{"did:key:z6Mk", "did:web:", "did:web:a%2Fb", "did:web:user%40host", "did:web:%zz", "did:web:example.com::x"} {
		_, _, err := documentURL("https", bad)
		assert.Error(t, err, bad)
	}
}

func TestRegisteredProvider(t *testing.T) {
	assert.Contains(t, auth.DefaultRegistry.Names(), ProviderName)

	v, err := auth.DefaultRegistry.Build(ProviderName, auth.Settings{
		"audience":      " did:web:a , ,did:web:b",
		"allowed_hosts": " LocalHost:9999 ,*.Example.org",
		"max_lifetime":  "15m",
		"timeout":       "2s",
		"scheme":        "http",
	})
	require.NoError(t, err)
	cfg := v.(*Verifier).Config()
	assert.Equal(t, []string{"did:web:a", "did:web:b"}, cfg.Audiences)
	assert.Equal(t, []string{"localhost:9999", "*.example.org"}, cfg.AllowedHosts)
	assert.Equal(t, 15*time.Minute, cfg.MaxLifetime)
	assert.Equal(t, 2*time.Second, cfg.Timeout)
	assert.Equal(t, "http", cfg.Scheme)

	v, err = auth.DefaultRegistry.Build(ProviderName, nil)
	require.NoError(t, err, "empty settings build a verifier that refuses every DAT")
	cfg = v.(*Verifier).Config()
	assert.Equal(t, DefaultMaxLifetime, cfg.MaxLifetime)
	assert.Equal(t, DefaultTimeout, cfg.Timeout)
	assert.Equal(t, DefaultScheme, cfg.Scheme)

	for _, bad := range []auth.Settings{{"max_lifetime": "soon"}, {"timeout": "0s"}, {"scheme": "ftp"}} {
		_, err := auth.DefaultRegistry.Build(ProviderName, bad)
		assert.ErrorIs(t, err, auth.ErrProviderConfig, "%v", bad)
	}
}

func TestWithMiddleware(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var calls atomic.Int32
	v := newVerifier(t, Config{Resolver: fixedResolver(testHolderDID, &key.PublicKey, &calls)})
	h := auth.Middleware(v)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := auth.PrincipalFrom(r.Context())
		w.Write([]byte(p.Subject))
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+sign(t, jwt.SigningMethodES256, key, validClaims(testHolderDID)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, testHolderDID, rec.Body.String())

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}
