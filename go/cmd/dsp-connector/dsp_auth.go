package main

import (
	"net/http"
	"os"
	"strings"

	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth"
	"github.com/DYNAMOS-UVA/DYNAMOS/pkg/auth/dat"
)

// Authentication of the DSP endpoints. Every DSP handler runs behind
// auth.Middleware with the dat provider (pkg/auth/dat): the middleware
// verifies the DAT and puts the participant Principal in the request
// context, and the handler reads the participant DID with participantFrom.
//
// The dat provider is configured from these variables (see
// docs/development_guide/Auth/Configuration.md):
//
//	DAT_AUDIENCE           DIDs of this connector (aud)
//	DAT_MAX_LIFETIME       longest DAT lifetime, default 1h
//	DID_WEB_ALLOWED_HOSTS  did:web hosts that may be fetched
//	DID_WEB_TIMEOUT        timeout of one DID document fetch, default 5s
//	DID_WEB_SCHEME         overrides didWebScheme (config_*.go)

// dspVerifier verifies DATs. configureDSPAuth sets it at startup; nil
// refuses every request.
var dspVerifier auth.Verifier

// configureDSPAuth builds the dat verifier. A bad setting stops the
// process; an empty audience or host list refuses every DAT.
func configureDSPAuth() {
	settings := auth.Settings{
		"audience":      os.Getenv("DAT_AUDIENCE"),
		"max_lifetime":  os.Getenv("DAT_MAX_LIFETIME"),
		"allowed_hosts": os.Getenv("DID_WEB_ALLOWED_HOSTS"),
		"timeout":       os.Getenv("DID_WEB_TIMEOUT"),
		"scheme":        didWebScheme,
	}
	v, err := auth.DefaultRegistry.Build(dat.ProviderName, settings)
	if err != nil {
		logger.Sugar().Fatalf("Failed to configure DAT verification: %v", err)
	}
	if len(settings.List("audience")) == 0 {
		logger.Sugar().Infow("DAT_AUDIENCE is empty: every DAT is refused")
	}
	if len(settings.List("allowed_hosts")) == 0 {
		logger.Sugar().Infow("DID_WEB_ALLOWED_HOSTS is empty: every DAT is refused")
	}
	dspVerifier = v
}

// dspAuthErrorWriter writes a DSP error in the shape of one endpoint
// family (catalog, negotiation or transfer, Provider or Consumer role).
type dspAuthErrorWriter func(w http.ResponseWriter, r *http.Request, status int, code, message string)

var (
	catalogAuthErrors dspAuthErrorWriter = func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		writeCatalogError(w, status, code, message)
	}
	providerNegotiationAuthErrors dspAuthErrorWriter = func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		writeNegotiationError(w, status, r.PathValue("providerPid"), "", code, message)
	}
	consumerNegotiationAuthErrors dspAuthErrorWriter = func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		writeNegotiationError(w, status, "", r.PathValue("consumerPid"), code, message)
	}
	providerTransferAuthErrors dspAuthErrorWriter = func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		writeTransferError(w, status, r.PathValue("providerPid"), "", code, message)
	}
	consumerTransferAuthErrors dspAuthErrorWriter = func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		writeTransferError(w, status, "", r.PathValue("consumerPid"), code, message)
	}
)

const missingAuthorizationMessage = "An Authorization header identifying the requesting participant is required."

// participantAuthError gives the DSP error for an authentication failure.
// When the DID document cannot be fetched now (auth.ErrUnavailable), the
// token may be valid, so the answer is 503 and the participant can try
// again. Every other failure is the same 401, so a caller cannot tell a
// missing header from a rejected token.
func participantAuthError(err error) (status int, code, message string) {
	if auth.StatusCode(err) == http.StatusServiceUnavailable {
		return http.StatusServiceUnavailable, "identity-unavailable", "The identity of the requesting participant cannot be verified now. Try again later."
	}
	return http.StatusUnauthorized, "missing-authorization", missingAuthorizationMessage
}

// dspAuth returns h behind auth.Middleware with dspVerifier. Failures are
// logged here, because the DSP response does not say why (issue #94), and
// answered with writeErr.
func dspAuth(writeErr dspAuthErrorWriter, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		onError := func(w http.ResponseWriter, r *http.Request, err error) {
			// err comes from pkg/auth and never contains the token.
			logger.Sugar().Infow("DSP request rejected", "path", r.URL.Path, "status", auth.StatusCode(err), "reason", err.Error())
			status, code, message := participantAuthError(err)
			writeErr(w, r, status, code, message)
		}
		auth.Middleware(dspVerifier, auth.WithErrorHandler(onError))(h).ServeHTTP(w, withBearerScheme(r))
	}
}

// withBearerScheme accepts a DAT sent without the "Bearer" scheme: DSP
// clients (for example EDC) send the token itself as the Authorization
// header. auth.Middleware reads only "Bearer <token>".
func withBearerScheme(r *http.Request) *http.Request {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if h == "" || strings.Contains(h, " ") {
		return r
	}
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+h)
	return r
}

// participantFrom returns the participant DID that dspAuth verified. ok is
// false when the request did not pass dspAuth.
func participantFrom(r *http.Request) (string, bool) {
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok || p.Kind != auth.KindParticipant || p.Subject == "" {
		return "", false
	}
	return p.Subject, true
}
