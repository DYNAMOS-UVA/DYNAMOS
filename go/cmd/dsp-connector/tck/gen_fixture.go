//go:build ignore

// gen_fixture makes the TCK's participant identity for one run: a new key
// pair, the DID document of fixtureDID (written to
// <out>/.well-known/did.json) and a signed DAT (printed on stdout).
//
// dsp-connector refuses a DAT without "exp", with a lifetime longer than
// DAT_MAX_LIFETIME, or with an "aud" that is not in DAT_AUDIENCE. So the
// token is made for each run, not committed: -aud must match DAT_AUDIENCE
// of the dsp-connector under test, and -ttl must cover the whole run and
// stay below DAT_MAX_LIFETIME (default 1h). The private key is never
// written to disk.
//
// Usage:
//
//	go run gen_fixture.go -out DIR -aud did:web:localhost%3A8090 [-ttl 30m]
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// fixtureDID is the identity this fixture proves - the whole point of a DAT
// (see dat_verification.go) is that the verified participant *is* this DID,
// not a claim read out of it. The seed programs in this directory key the
// TCK's Relations entries by exactly this string.
const fixtureDID = "did:web:localhost%3A9999"

func main() {
	out := flag.String("out", "", "directory to write .well-known/did.json to (required)")
	aud := flag.String("aud", "", "DID of the dsp-connector under test, the DAT's aud (required)")
	ttl := flag.Duration("ttl", 30*time.Minute, "lifetime of the DAT")
	flag.Parse()
	if *out == "" || *aud == "" || *ttl <= 0 {
		flag.Usage()
		os.Exit(2)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}

	doc := map[string]interface{}{
		"@context": []string{"https://www.w3.org/ns/did/v1"},
		"id":       fixtureDID,
		"verificationMethod": []map[string]interface{}{
			{
				"id":         fixtureDID + "#key-1",
				"type":       "JsonWebKey2020",
				"controller": fixtureDID,
				"publicKeyJwk": map[string]string{
					"kty": "EC",
					"crv": "P-256",
					"x":   base64.RawURLEncoding.EncodeToString(priv.X.FillBytes(make([]byte, 32))),
					"y":   base64.RawURLEncoding.EncodeToString(priv.Y.FillBytes(make([]byte, 32))),
				},
			},
		},
	}
	docJSON, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		panic(err)
	}
	dir := filepath.Join(*out, ".well-known")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "did.json"), docJSON, 0o644); err != nil {
		panic(err)
	}

	now := time.Now()
	dat := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
		"iss": fixtureDID,
		"sub": fixtureDID,
		"aud": *aud,
		"iat": now.Unix(),
		"exp": now.Add(*ttl).Unix(),
	})
	datSigned, err := dat.SignedString(priv)
	if err != nil {
		panic(err)
	}

	fmt.Fprintf(os.Stderr, "Wrote %s/did.json; DAT for %s valid until %s\n", dir, *aud, now.Add(*ttl).UTC().Format(time.RFC3339))
	fmt.Println(datSigned)
}
