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
	"context"
	"net/http"
	"strings"

	"github.com/wso2/agent-manager/agent-manager-service/pkg/httpx"
)

// ShadowScanTokenVerifier verifies a scan token and returns the organization
// (OU id) it acts for. services.ShadowScanTokenSigner implements it.
type ShadowScanTokenVerifier interface {
	VerifyScanToken(token string) (ouID string, err error)
}

type shadowPublisherOrgKey struct{}

// ShadowPublisherAuthMiddleware admits only a scan token: a token this
// service signed for one organization and handed to a source code scan
// command, carrying the scan publish scope (amp:shadow_agent:publish) and no
// other scope. Every other token is refused: a sign-in token, even one whose
// role grants everything, an agent token and a workload token. It runs in
// place of JWTAuthMiddleware, which never accepts a scan token's issuer.
func ShadowPublisherAuthMiddleware(verifier ShadowScanTokenVerifier) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			raw = strings.TrimSpace(raw)
			if !ok || raw == "" {
				notifyAuthFailure(r, "missing-header")
				httpx.WriteErrorResponse(w, http.StatusUnauthorized, "a scan token is required")
				return
			}
			ouID, err := verifier.VerifyScanToken(raw)
			if err != nil {
				notifyAuthFailure(r, "invalid-scan-token")
				httpx.WriteErrorResponse(w, http.StatusUnauthorized, "invalid scan token")
				return
			}
			// The token itself binds the publish to its scan (the scan keeps
			// its SHA-256), so it travels on with the request.
			ctx := ContextWithJWT(r.Context(), raw)
			ctx = context.WithValue(ctx, shadowPublisherOrgKey{}, ouID)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// ShadowPublisherOrg returns the organization a scan token acts for, or ""
// when the request did not come through ShadowPublisherAuthMiddleware.
func ShadowPublisherOrg(ctx context.Context) string {
	ouID, _ := ctx.Value(shadowPublisherOrgKey{}).(string)
	return ouID
}
