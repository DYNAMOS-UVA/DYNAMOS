package main

import (
	"crypto"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// did:web resolution. dsp-connector fetches the DID document of every DAT
// issuer, so the fetch is limited:
//
//   - Only hosts in DID_WEB_ALLOWED_HOSTS are fetched (comma-separated).
//     An entry is a did:web host segment as it is after percent-decoding
//     ("host" or "host:port"), or "*.example.com" for every subdomain of
//     example.com on the default port. With an empty list every DID is
//     refused, and nothing is fetched.
//   - The fetch has a total timeout (DID_WEB_TIMEOUT, a Go duration,
//     default 5s) and shorter dial and TLS timeouts. It does not follow
//     redirects, and it reads at most didDocumentMaxBytes.
//   - A DID host that cannot be reached, times out or answers 5xx or 429
//     gives ErrDIDUnavailable: the token may be valid, but it cannot be
//     checked now. The DSP endpoints answer 503 for it, not 401. Every
//     other failure (not allowed, 404, a bad document) gives ErrDATInvalid.

// ErrDIDUnavailable means the DID document could not be fetched now. It
// does not wrap ErrDATInvalid.
var ErrDIDUnavailable = errors.New("dat: DID document unavailable")

// didWebAllowedHosts are the did:web hosts that may be fetched, lowercase.
var didWebAllowedHosts []string

// didWebTimeout bounds one DID document fetch.
var didWebTimeout = 5 * time.Second

// didDocumentMaxBytes is the largest DID document read.
const didDocumentMaxBytes = 64 << 10

// didHTTPClient fetches DID documents. configureDIDWeb rebuilds it with
// the configured timeout; tests replace it.
var didHTTPClient = newDIDHTTPClient(didWebTimeout)

func newDIDHTTPClient(timeout time.Duration) *http.Client {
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

// configureDIDWeb reads DID_WEB_ALLOWED_HOSTS and DID_WEB_TIMEOUT. A bad
// DID_WEB_TIMEOUT stops the process.
func configureDIDWeb() {
	didWebAllowedHosts = nil
	for _, h := range splitCommaList(os.Getenv("DID_WEB_ALLOWED_HOSTS")) {
		didWebAllowedHosts = append(didWebAllowedHosts, strings.ToLower(h))
	}
	if len(didWebAllowedHosts) == 0 {
		logger.Sugar().Infow("DID_WEB_ALLOWED_HOSTS is empty: every DAT is refused")
	}
	if v := os.Getenv("DID_WEB_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			logger.Sugar().Fatalf("DID_WEB_TIMEOUT must be a positive Go duration (for example 5s), got %q", v)
		}
		didWebTimeout = d
	}
	didHTTPClient = newDIDHTTPClient(didWebTimeout)
}

// didHostAllowed reports whether host (the decoded did:web host segment,
// "host" or "host:port") is in didWebAllowedHosts.
func didHostAllowed(host string) bool {
	host = strings.ToLower(host)
	for _, a := range didWebAllowedHosts {
		if a == host {
			return true
		}
		if suffix, ok := strings.CutPrefix(a, "*."); ok && strings.HasSuffix(host, "."+suffix) && !strings.Contains(host, ":") {
			return true
		}
	}
	return false
}

// didWebHost returns the decoded host segment of a did:web DID.
func didWebHost(did string) (string, error) {
	rest, ok := strings.CutPrefix(did, "did:web:")
	if !ok {
		return "", fmt.Errorf("%w: unsupported DID method %q", ErrDATInvalid, did)
	}
	seg, _, _ := strings.Cut(rest, ":")
	host, err := url.PathUnescape(seg)
	if err != nil || host == "" {
		return "", fmt.Errorf("%w: bad did:web host segment", ErrDATInvalid)
	}
	if strings.ContainsAny(host, "/?#@") {
		return "", fmt.Errorf("%w: bad did:web host segment", ErrDATInvalid)
	}
	return host, nil
}

// resolveDIDWeb fetches the DID document of did and returns its first
// verification key. See the rules at the top of this file.
func resolveDIDWeb(did string) (crypto.PublicKey, error) {
	host, err := didWebHost(did)
	if err != nil {
		return nil, err
	}
	if !didHostAllowed(host) {
		return nil, fmt.Errorf("%w: DID host %q is not in DID_WEB_ALLOWED_HOSTS", ErrDATInvalid, host)
	}
	docURL, err := didWebDocumentURL(did)
	if err != nil {
		return nil, err
	}

	resp, err := didHTTPClient.Get(docURL)
	if err != nil {
		// Dial, TLS and timeout errors: the DID host is not reachable now.
		return nil, fmt.Errorf("%w: fetching DID document of %q: %v", ErrDIDUnavailable, host, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode >= 500, resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("%w: DID document fetch from %q returned %d", ErrDIDUnavailable, host, resp.StatusCode)
	default:
		return nil, fmt.Errorf("%w: DID document fetch from %q returned %d", ErrDATInvalid, host, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, didDocumentMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: reading DID document of %q: %v", ErrDIDUnavailable, host, err)
	}
	if len(body) > didDocumentMaxBytes {
		return nil, fmt.Errorf("%w: DID document is larger than %d bytes", ErrDATInvalid, didDocumentMaxBytes)
	}

	var doc struct {
		ID                 string `json:"id"`
		VerificationMethod []struct {
			ID           string `json:"id"`
			PublicKeyJwk *jwk   `json:"publicKeyJwk"`
		} `json:"verificationMethod"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("%w: parsing DID document: %v", ErrDATInvalid, err)
	}
	if doc.ID != did {
		return nil, fmt.Errorf("%w: DID document id %q does not match %q", ErrDATInvalid, doc.ID, did)
	}
	if len(doc.VerificationMethod) == 0 || doc.VerificationMethod[0].PublicKeyJwk == nil {
		return nil, fmt.Errorf("%w: DID document has no usable verificationMethod", ErrDATInvalid)
	}
	return doc.VerificationMethod[0].PublicKeyJwk.publicKey()
}
