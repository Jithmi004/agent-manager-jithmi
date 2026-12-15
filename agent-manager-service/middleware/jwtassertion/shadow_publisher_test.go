// Copyright (c) 2026, Choreo Labs LLC. (https://choreolabs.com).
//
// Choreo Labs LLC licenses this file to you under the Apache License,
// Version 2.0 (the "License"); you may not use this file except
// in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package jwtassertion

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// stubScanVerifier admits only the token "good", for jwksTestOrg.
type stubScanVerifier struct{ calls int }

func (v *stubScanVerifier) VerifyScanToken(token string) (string, error) {
	v.calls++
	if token != "good" {
		return "", errors.New("not a scan token")
	}
	return jwksTestOrg, nil
}

func TestShadowPublisherAuthMiddleware(t *testing.T) {
	verifier := &stubScanVerifier{}
	var reachedOrg, reachedJWT string
	reached := false
	handler := ShadowPublisherAuthMiddleware(verifier)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		reachedOrg, reachedJWT = ShadowPublisherOrg(r.Context()), GetJWTFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	serve := func(header string) int {
		reached = false
		req := httptest.NewRequest(http.MethodPost, "/api/v1/shadow-agent-publisher/scans/s/results", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	for name, header := range map[string]string{
		"no header":         "",
		"empty bearer":      "Bearer ",
		"not a bearer":      "Basic Z29vZA==",
		"another token":     "Bearer a-sign-in-token",
		"lower-case bearer": "bearer good",
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			if code := serve(header); code != http.StatusUnauthorized || reached {
				t.Fatalf("status = %d, reached = %v; want 401 and not reached", code, reached)
			}
		})
	}
	t.Run("admits a scan token", func(t *testing.T) {
		if code := serve("Bearer good"); code != http.StatusOK || !reached {
			t.Fatalf("status = %d, reached = %v; want 200 and reached", code, reached)
		}
		if reachedOrg != jwksTestOrg {
			t.Errorf("ShadowPublisherOrg = %q, want %q", reachedOrg, jwksTestOrg)
		}
		if reachedJWT != "good" {
			t.Errorf("the token travels on for the scan binding; got %q", reachedJWT)
		}
	})
}

func TestShadowPublisherOrgOutsideThePublisher(t *testing.T) {
	ctx := ContextWithTokenClaims(t.Context(), &TokenClaims{OuId: jwksTestOrg, Scope: "amp:shadow_agent:publish"})
	if got := ShadowPublisherOrg(ctx); got != "" {
		t.Errorf("ShadowPublisherOrg(sign-in claims) = %q, want \"\"", got)
	}
}

// A scan token is signed with a key the sign-in check may trust (in file mode
// it trusts this service's own keys), so its issuer and audience are what keep
// it out: neither is ever a sign-in issuer or audience.
func TestJWTAuthRefusesAScanToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	withJWKS(t, key, jwksTestAudience)
	scan := TokenClaims{
		OuId: jwksTestOrg, Scope: "amp:shadow_agent:publish",
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: "agent-manager-service/shadow-scan", Subject: jwksTestOrg,
			Audience:  jwt.ClaimStrings{"amp-shadow-publisher"},
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, scan)
	token.Header["kid"] = jwksTestKid
	token.Header["typ"] = "amp-shadow-scan+jwt"
	signed, err := token.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validateJWTWithJWKS(signed); !errors.Is(err, ErrBadIssuer) {
		t.Fatalf("validateJWTWithJWKS(scan token) = %v, want ErrBadIssuer", err)
	}

	reached := false
	h := JWTAuthMiddleware("Authorization", "")(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/shadow-agents/scans", nil)
	req.Header.Set("Authorization", "Bearer "+signed)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || reached {
		t.Fatalf("status = %d, reached = %v; want 401 and not reached", rec.Code, reached)
	}
}
