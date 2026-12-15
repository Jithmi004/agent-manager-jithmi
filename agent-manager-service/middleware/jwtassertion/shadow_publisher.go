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

	"github.com/wso2/agent-manager/agent-manager-service/config"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/httpx"
	"github.com/wso2/agent-manager/agent-manager-service/rbac"
)

// ShadowPublisherAuthMiddleware admits only a scan token: a token this
// service obtained for one organization from the sign-in ThunderID (THUNDER_BASE_URL) with the
// scan client (SHADOW_RUNNER_CLIENT_ID), a client of its own that no other
// service trusts, and handed to a source code scan command. It must have been
// issued to that client and carry the organization it was issued for (ouId),
// and carry the scan publish scope (amp:shadow_agent:publish) and no other
// scope. A token of this service's own client (IDP_CLIENT_ID) is refused even
// with that scope alone, and so is every token while the scan client is unset
// or is IDP_CLIENT_ID. A user token is refused even when its role grants that
// permission, and so is any token with another scope.
// Must be applied after JWTAuthMiddleware so that claims are already in context.
func ShadowPublisherAuthMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ShadowPublisherOrg(r.Context()) == "" {
				httpx.WriteErrorResponse(w, http.StatusForbidden, "insufficient permissions")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ShadowPublisherOrg returns the organization a scan token acts for, or ""
// when the request's token is not a scan token (see
// ShadowPublisherAuthMiddleware).
func ShadowPublisherOrg(ctx context.Context) string {
	cfg := config.GetConfig()
	if cfg == nil {
		return ""
	}
	scanClient := strings.TrimSpace(cfg.ShadowRunner.ClientID)
	if scanClient == strings.TrimSpace(cfg.IDP.ClientID) {
		// No fallback: the service's own client never issues scan tokens.
		return ""
	}
	return scanClientOrg(ctx, scanClient)
}

// scanClientOrg returns the organization of a token scanClient obtained for
// one organization with the scan publish scope and no other scope, or "" for
// any other token, and for every token when scanClient is empty.
func scanClientOrg(ctx context.Context, scanClient string) string {
	claims := GetTokenClaims(ctx)
	if claims == nil {
		return ""
	}
	if scanClient == "" || strings.TrimSpace(claims.ClientID) != scanClient {
		return ""
	}
	if !HasOnlyScope(claims.Scope, rbac.ShadowAgentPublish.Scope()) {
		return ""
	}
	return strings.TrimSpace(claims.OuId)
}

// HasOnlyScope reports whether scopeClaim, a space-separated scope claim, holds
// scope and no other scope (repeating it is allowed). A scan token is
// recognised by this: carrying scope alongside anything else would make it a
// broader token than a scan needs, and one this service never issues as a scan
// token.
func HasOnlyScope(scopeClaim, scope string) bool {
	granted := strings.Fields(scopeClaim)
	if scope == "" || len(granted) == 0 {
		return false
	}
	for _, s := range granted {
		if s != scope {
			return false
		}
	}
	return true
}
