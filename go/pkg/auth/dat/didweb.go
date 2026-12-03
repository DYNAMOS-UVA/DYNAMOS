package dat

import (
	"context"
	"crypto"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth/internal/jwk"
)

// MaxDocumentBytes is the largest DID document read.
const MaxDocumentBytes = 64 << 10

func newHTTPClient(timeout time.Duration) *http.Client {
	step := min(timeout, 3*time.Second)
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: step}).DialContext,
			TLSHandshakeTimeout:   step,
			ResponseHeaderTimeout: timeout,
			MaxIdleConns:          10,
			IdleConnTimeout:       30 * time.Second,
		},
		// A redirect could send the fetch to a host that is not allowed.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type didWebResolver struct {
	cfg    *Config
	client *http.Client
}

// hostAllowed reports whether host (the decoded did:web host segment,
// "host" or "host:port") is in AllowedHosts. "*.example.com" matches
// every subdomain of example.com on the default port, not example.com.
func hostAllowed(allowed []string, host string) bool {
	host = strings.ToLower(host)
	for _, a := range allowed {
		if a == host {
			return true
		}
		if suffix, ok := strings.CutPrefix(a, "*."); ok && strings.HasSuffix(host, "."+suffix) && !strings.Contains(host, ":") {
			return true
		}
	}
	return false
}

// documentURL maps a did:web DID to the URL of its DID document:
// did:web:{host%3Aport}:{path...} -> {scheme}://{host}:{port}/{path...}/did.json,
// or {scheme}://{host}/.well-known/did.json with no path. It also returns
// the decoded host segment.
func documentURL(scheme, did string) (docURL, host string, err error) {
	rest, ok := strings.CutPrefix(did, "did:web:")
	if !ok {
		return "", "", fmt.Errorf("%w: unsupported DID method %q", errInvalid, did)
	}
	segments := strings.Split(rest, ":")
	host, err = url.PathUnescape(segments[0])
	if err != nil || host == "" || strings.ContainsAny(host, "/?#@") {
		return "", "", fmt.Errorf("%w: bad did:web host segment", errInvalid)
	}
	if len(segments) == 1 {
		return fmt.Sprintf("%s://%s/.well-known/did.json", scheme, host), host, nil
	}
	path := make([]string, len(segments)-1)
	for i, seg := range segments[1:] {
		p, err := url.PathUnescape(seg)
		if err != nil || p == "" {
			return "", "", fmt.Errorf("%w: bad did:web path segment", errInvalid)
		}
		path[i] = url.PathEscape(p)
	}
	return fmt.Sprintf("%s://%s/%s/did.json", scheme, host, strings.Join(path, "/")), host, nil
}

// resolve fetches the DID document of did and returns its first
// verification key.
func (r didWebResolver) resolve(ctx context.Context, did string) (crypto.PublicKey, error) {
	docURL, host, err := documentURL(r.cfg.Scheme, did)
	if err != nil {
		return nil, err
	}
	if !hostAllowed(r.cfg.AllowedHosts, host) {
		return nil, fmt.Errorf("%w: DID host %q is not allowed", errInvalid, host)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, docURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalid, err)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		// Dial, TLS and timeout errors: the DID host is not reachable now.
		return nil, fmt.Errorf("%w: fetching DID document of %q: %v", errUnavailable, host, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode >= 500, resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("%w: DID document fetch from %q returned %d", errUnavailable, host, resp.StatusCode)
	default:
		return nil, fmt.Errorf("%w: DID document fetch from %q returned %d", errInvalid, host, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxDocumentBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: reading DID document of %q: %v", errUnavailable, host, err)
	}
	if len(body) > MaxDocumentBytes {
		return nil, fmt.Errorf("%w: DID document is larger than %d bytes", errInvalid, MaxDocumentBytes)
	}

	var doc struct {
		ID                 string `json:"id"`
		VerificationMethod []struct {
			PublicKeyJwk *jwk.Key `json:"publicKeyJwk"`
		} `json:"verificationMethod"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("%w: parsing DID document: %v", errInvalid, err)
	}
	if doc.ID != did {
		return nil, fmt.Errorf("%w: DID document id %q does not match %q", errInvalid, doc.ID, did)
	}
	if len(doc.VerificationMethod) == 0 || doc.VerificationMethod[0].PublicKeyJwk == nil {
		return nil, fmt.Errorf("%w: DID document has no usable verificationMethod", errInvalid)
	}
	key, err := doc.VerificationMethod[0].PublicKeyJwk.PublicKey()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalid, err)
	}
	return key, nil
}
