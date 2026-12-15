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

package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ocShadowPublishScope = "amp:shadow_agent:publish"

// btOrg is the organization the tokens are minted for; btClientID and
// btClientSecret are this service's own client (IDP_CLIENT_ID).
const (
	btOrg          = "6f1e2c3d-0000-4000-8000-000000000001"
	btClientID     = "amp-api-client"
	btClientSecret = "system-secret"
)

// btToken returns a JWT with the given claims, as the identity provider issues it.
func btToken(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("test-signing-key"))
	require.NoError(t, err)
	return token
}

// btClaims are the claims of a token the identity provider issued to clientID
// for the organization, with a scope the caller replaces.
func btClaims(ouID, clientID string, expiresIn time.Duration) jwt.MapClaims {
	return jwt.MapClaims{
		"ouId":      ouID,
		"client_id": clientID,
		"aud":       clientID,
		"scope":     "amp:agent:read",
		"exp":       time.Now().Add(expiresIn).Unix(),
	}
}

// btIdP is a fake identity provider token endpoint. It records the request it
// received and answers with status and body.
type btIdP struct {
	mu        sync.Mutex
	path      string
	authz     string
	grantType string
	form      map[string][]string
	calls     int
	status    int
	body      string
}

func (f *btIdP) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.calls++
		f.path = r.URL.Path
		f.authz = r.Header.Get("Authorization")
		f.grantType = r.PostForm.Get("grant_type")
		f.form = r.PostForm
		status, body := f.status, f.body
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestOrgClientTokenMinter_MintsATokenForTheRequestedScope(t *testing.T) {
	claims := btClaims(btOrg, btClientID, time.Hour)
	claims["scope"] = ocShadowPublishScope
	token := btToken(t, claims)
	idp := &btIdP{status: http.StatusOK, body: `{"access_token":"` + token + `"}`}
	srv := idp.server(t)
	minter := newOrgClientTokenMinter(srv.URL+"/oauth2/token", btClientID, btClientSecret, "", true, srv.Client())

	got, expiresAt, err := minter.mint(context.Background(), btOrg, ocShadowPublishScope, 10*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, token, got)
	assert.WithinDuration(t, time.Unix(claims["exp"].(int64), 0), expiresAt, 0, "the expiry is the token's own")
	assert.Equal(t, "/ou/"+btOrg+"/oauth2/token", idp.path)
	assert.Equal(t, []string{ocShadowPublishScope}, idp.form["scope"], "only the requested scope is requested")
}

func TestOrgClientTokenMinter_RefusesATokenForAnotherScope(t *testing.T) {
	// The identity provider answers with a token of another scope instead.
	token := btToken(t, btClaims(btOrg, btClientID, time.Hour))
	idp := &btIdP{status: http.StatusOK, body: `{"access_token":"` + token + `"}`}
	srv := idp.server(t)
	minter := newOrgClientTokenMinter(srv.URL+"/oauth2/token", btClientID, btClientSecret, "", true, srv.Client())

	got, expiresAt, err := minter.mint(context.Background(), btOrg, ocShadowPublishScope, 10*time.Minute)
	require.Error(t, err)
	assert.Empty(t, got)
	assert.True(t, expiresAt.IsZero())
	assert.Contains(t, err.Error(), "not only")
	assert.NotContains(t, err.Error(), token, "the token must never appear in an error")
}

func TestOrgClientTokenMinter_WithoutTheOrgEndpointAsksTheTokenURLItself(t *testing.T) {
	claims := btClaims(btOrg, btClientID, time.Hour)
	claims["scope"] = ocShadowPublishScope
	token := btToken(t, claims)
	idp := &btIdP{status: http.StatusOK, body: `{"access_token":"` + token + `"}`}
	srv := idp.server(t)
	minter := newOrgClientTokenMinter(srv.URL+"/oauth2/token", btClientID, btClientSecret, "", false, srv.Client())

	got, _, err := minter.mint(context.Background(), btOrg, ocShadowPublishScope, 10*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, token, got)
	assert.Equal(t, "/oauth2/token", idp.path, "the plain token endpoint, not /ou/<ouId>/oauth2/token")
}

func TestOrgClientTokenMinter_WithoutTheOrgEndpointRefusesNoOrganization(t *testing.T) {
	// A token naming no organization would match an empty request.
	claims := btClaims("", btClientID, time.Hour)
	claims["scope"] = ocShadowPublishScope
	idp := &btIdP{status: http.StatusOK, body: `{"access_token":"` + btToken(t, claims) + `"}`}
	srv := idp.server(t)
	minter := newOrgClientTokenMinter(srv.URL+"/oauth2/token", btClientID, btClientSecret, "", false, srv.Client())

	got, _, err := minter.mint(context.Background(), "", ocShadowPublishScope, 10*time.Minute)
	require.Error(t, err)
	assert.Empty(t, got)
	assert.Empty(t, idp.path, "refused before any request")
}

func TestOrgClientTokenMinter_WithoutTheOrgEndpointRefusesAnotherOrganization(t *testing.T) {
	// The client belongs to another organization than the one requested.
	claims := btClaims("other-org", btClientID, time.Hour)
	claims["scope"] = ocShadowPublishScope
	token := btToken(t, claims)
	idp := &btIdP{status: http.StatusOK, body: `{"access_token":"` + token + `"}`}
	srv := idp.server(t)
	minter := newOrgClientTokenMinter(srv.URL+"/oauth2/token", btClientID, btClientSecret, "", false, srv.Client())

	got, expiresAt, err := minter.mint(context.Background(), btOrg, ocShadowPublishScope, 10*time.Minute)
	require.Error(t, err)
	assert.Empty(t, got)
	assert.True(t, expiresAt.IsZero())
	assert.Contains(t, err.Error(), `issued for organization "other-org", not "`+btOrg+`"`)
	assert.Contains(t, err.Error(), "AMP_SHADOW_RUNNER_ORG_TOKEN_ENDPOINT_ENABLED is false")
	assert.NotContains(t, err.Error(), token, "the token must never appear in an error")
}
