//go:build integration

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

package tests

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/agent-manager/agent-manager-service/config"
	"github.com/wso2/agent-manager/agent-manager-service/db"
	"github.com/wso2/agent-manager/agent-manager-service/middleware/jwtassertion"
	"github.com/wso2/agent-manager/agent-manager-service/models"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/apiv1"
	"github.com/wso2/agent-manager/agent-manager-service/rbac"
	"github.com/wso2/agent-manager/agent-manager-service/repositories"
	"github.com/wso2/agent-manager/agent-manager-service/tests/apitestutils"
	"github.com/wso2/agent-manager/agent-manager-service/wiring"
)

// shadowScanPublishBody is a scan command's results: one agent in one
// repository.
const shadowScanPublishBody = `{"complete":true,"scannedRepositories":["acme/agent"],"failedRepositories":[],
	"agents":[{"externalId":"acme/agent:agent.py","name":"agent","repository":"agent",
	"attributes":{"reviewedBy":"rules"},
	"evidence":[{"code":"github.d2_agent_import","source":"agent.py","observed":{}}]}]}`

// shadowScanTokenClient is the scan client (SHADOW_RUNNER_CLIENT_ID), a
// client of its own; shadowServiceClient is this service's own client
// (IDP_CLIENT_ID), which never issues scan tokens.
const (
	shadowScanTokenClient = "amp-shadow-scan-client-test"
	shadowServiceClient   = "amp-api-client-test"
)

// withScanCommands sets the public address scan commands publish to, so the
// app built after it can create them.
func withScanCommands(t *testing.T) {
	t.Helper()
	cfg := config.GetConfig()
	orig := cfg.ServerPublicURL
	cfg.ServerPublicURL = "https://amp.example.com"
	t.Cleanup(func() { cfg.ServerPublicURL = orig })
}

// withScanClient sets this service's own client and the scan client, with no
// scan client secret: direct upload is then unavailable whatever the sign-in.
func withScanClient(t *testing.T) {
	t.Helper()
	cfg := config.GetConfig()
	origClient, origRunner := cfg.IDP.ClientID, cfg.ShadowRunner
	cfg.IDP.ClientID = shadowServiceClient
	cfg.ShadowRunner.ClientID = shadowScanTokenClient
	cfg.ShadowRunner.ClientSecret = ""
	if cfg.ShadowRunner.Image == "" {
		// A source build has no default image.
		cfg.ShadowRunner.Image = "amp-agent-discovery-scanner:dev"
	}
	t.Cleanup(func() { cfg.IDP.ClientID, cfg.ShadowRunner = origClient, origRunner })
}

// shadowRepo is the shadow agent repository on the integration database.
func shadowRepo(t *testing.T) repositories.ShadowAgentRepository {
	t.Helper()
	cfg := *config.GetConfig()
	key, err := wiring.ProvideEncryptionKey(cfg)
	require.NoError(t, err)
	refKeys, err := wiring.ProvideSecretRefKeys(cfg, key)
	require.NoError(t, err)
	vaults, err := wiring.ProvideSecretVaults(cfg, refKeys)
	require.NoError(t, err)
	return repositories.NewShadowAgentRepository(db.GetDB(), repositories.NewSecretStore(vaults))
}

// githubConnection saves a GitHub connection of the organization.
func githubConnection(t *testing.T, repo repositories.ShadowAgentRepository, org uuid.UUID) *models.ShadowConnection {
	t.Helper()
	conn := &models.ShadowConnection{
		ID: uuid.New(), OrgID: org, Name: "repos", Provider: models.ShadowProviderGitHub,
		Config: models.ShadowConnectionConfig{
			Endpoints: map[string]string{"api": "https://api.github.com"}, Organization: "acme", AllRepositories: true,
		},
		SecretHints: map[string]string{},
	}
	require.NoError(t, repo.CreateConnection(context.Background(), conn))
	t.Cleanup(func() { _, _ = repo.DeleteConnection(context.Background(), org, conn.ID) })
	return conn
}

// claimsMiddleware puts the claims *current points at on every request, as
// the JWT middleware does for a verified token, with the raw token *raw.
func claimsMiddleware(current **jwtassertion.TokenClaims, raw *string) jwtassertion.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := jwtassertion.ContextWithTokenClaimsAndScope(r.Context(), *current)
			ctx = jwtassertion.ContextWithJWT(ctx, *raw)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// pendingScanWithToken creates a pending scan of conn whose scan token is
// token, as creating a scan command with direct upload does.
func pendingScanWithToken(
	t *testing.T, repo repositories.ShadowAgentRepository, org, connID uuid.UUID, token string,
) *models.ShadowScan {
	t.Helper()
	hash := sha256.Sum256([]byte(token))
	scan := &models.ShadowScan{
		ID: uuid.New(), OrgID: org, Status: models.ShadowScanPending, ConnectionIDs: []string{connID.String()},
		Options: models.ShadowScanOptions{DirectUpload: true}, ScanTokenSHA256: hash[:],
		Results: []models.ShadowScanConnectionResult{},
	}
	require.NoError(t, repo.CreatePendingScan(context.Background(), scan))
	t.Cleanup(func() { db.GetDB().Exec("DELETE FROM shadow_scans WHERE id = ?", scan.ID) })
	return scan
}

// scopesOf is the scope claim of a token holding perms.
func scopesOf(perms []rbac.Permission) string {
	scopes := make([]string, 0, len(perms))
	for _, p := range perms {
		scopes = append(scopes, p.Scope())
	}
	return strings.Join(scopes, " ")
}

// TestShadowScanPublishThroughTheRouteStack sends a publish through the real
// route stack (the permission check, then the scan token check): a scan token
// (the scan client, the publish scope alone) reaches the handler and finishes
// the scan; an Admin's user token, whose role holds the publish permission, a
// token of this service's own client and tokens with other scopes do not.
func TestShadowScanPublishThroughTheRouteStack(t *testing.T) {
	withScanCommands(t)
	withScanClient(t)
	ctx := context.Background()
	ouID, handle := freshOrg()
	org := uuid.MustParse(ouID)
	repo := shadowRepo(t)
	conn := githubConnection(t, repo, org)
	const scanToken, otherScanToken = "scan-token-1", "scan-token-2"
	scan := pendingScanWithToken(t, repo, org, conn.ID, scanToken)
	otherScan := pendingScanWithToken(t, repo, org, conn.ID, otherScanToken)

	exp := jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}
	adminClaims := &jwtassertion.TokenClaims{
		Sub: "admin-user", OuId: ouID, OuHandle: handle, ClientID: "amp-console", Scope: scopesOf(adminScopes()),
		RegisteredClaims: exp,
	}
	current := adminClaims
	raw := scanToken
	app := apitestutils.MakeAppClientWithDeps(t, wiring.TestClients{
		PlatformRepository: repositories.NewPlatformRepo(db.GetDB()),
		SecretMgmtClient:   apitestutils.CreateMockSecretManagementClient(),
	}, claimsMiddleware(&current, &raw))
	send := func(path, body string, claims *jwtassertion.TokenClaims) (int, string) {
		current = claims
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		app.ServeHTTP(rr, req)
		return rr.Code, rr.Body.String()
	}
	publishBodyTo := func(scanID uuid.UUID, body string, claims *jwtassertion.TokenClaims) (int, string) {
		return send("/api/v1/shadow-agent-publisher/scans/"+scanID.String()+"/results", body, claims)
	}
	publishTo := func(scanID uuid.UUID, claims *jwtassertion.TokenClaims) (int, string) {
		return publishBodyTo(scanID, shadowScanPublishBody, claims)
	}
	publish := func(claims *jwtassertion.TokenClaims) (int, string) { return publishTo(scan.ID, claims) }

	// Without direct upload (here: no scan client secret), a scan command
	// with direct upload is refused and one without it is created.
	runnerScans := "/api/v1/shadow-agents/connections/" + conn.ID.String() + "/runner-scans"
	code, resp := send(runnerScans, `{"directUpload":true}`, adminClaims)
	assert.Equal(t, http.StatusServiceUnavailable, code, resp)
	assert.Contains(t, resp, "direct upload is not available")
	code, resp = send(runnerScans, `{}`, adminClaims)
	require.Equal(t, http.StatusCreated, code, resp)
	created := decodeAs[apiv1.ShadowRunnerScanResponse](t, []byte(resp))
	t.Cleanup(func() { db.GetDB().Exec("DELETE FROM shadow_scans WHERE id = ?", created.ScanId) })
	assert.Nil(t, created.Token, "without direct upload no token is issued")

	refused := map[string]*jwtassertion.TokenClaims{
		"an Admin's user token": adminClaims,
		"a user token with only the publish scope": {
			Sub: "admin-user", OuId: ouID, OuHandle: handle, ClientID: "amp-console",
			Scope: rbac.ShadowAgentPublish.Scope(), RegisteredClaims: exp,
		},
		"the scan client with another scope too": {
			OuId: ouID, OuHandle: handle, ClientID: shadowScanTokenClient,
			Scope: rbac.ShadowAgentPublish.Scope() + " " + rbac.ShadowAgentCreate.Scope(), RegisteredClaims: exp,
		},
		"the scan client with another scope": {
			OuId: ouID, OuHandle: handle, ClientID: shadowScanTokenClient, Scope: rbac.AgentRead.Scope(), RegisteredClaims: exp,
		},
		"this service's own client with only the publish scope": {
			OuId: ouID, OuHandle: handle, ClientID: shadowServiceClient, Scope: rbac.ShadowAgentPublish.Scope(),
			RegisteredClaims: exp,
		},
	}
	for name, claims := range refused {
		code, resp := publish(claims)
		assert.Equal(t, http.StatusForbidden, code, "%s: %s", name, resp)
	}
	scanTokenClaims := &jwtassertion.TokenClaims{
		OuId: ouID, OuHandle: handle, ClientID: shadowScanTokenClient, Scope: rbac.ShadowAgentPublish.Scope(),
		RegisteredClaims: exp,
	}
	// A valid scan token of the same organization, issued for another scan.
	raw = otherScanToken
	code, resp = publish(scanTokenClaims)
	assert.Equal(t, http.StatusForbidden, code, "another scan's token: %s", resp)
	raw = scanToken
	// A scan token of another organization does not find the scan.
	stranger, strangerHandle := freshOrg()
	code, resp = publish(&jwtassertion.TokenClaims{
		OuId: stranger, OuHandle: strangerHandle, ClientID: shadowScanTokenClient,
		Scope: rbac.ShadowAgentPublish.Scope(), RegisteredClaims: exp,
	})
	assert.Equal(t, http.StatusNotFound, code, "another organization's scan token: %s", resp)

	got, err := repo.GetScan(ctx, org, scan.ID)
	require.NoError(t, err)
	require.Equal(t, models.ShadowScanPending, got.Status, "a refused token changes nothing")

	code, resp = publish(scanTokenClaims)
	require.Equal(t, http.StatusOK, code, resp)
	assert.Contains(t, resp, `"status":"succeeded"`)
	assert.Contains(t, resp, `"findingsCount":1`)

	got, err = repo.GetScan(ctx, org, scan.ID)
	require.NoError(t, err)
	assert.Equal(t, models.ShadowScanSucceeded, got.Status)
	bodySum := sha256.Sum256([]byte(shadowScanPublishBody))
	assert.Equal(t, bodySum[:], got.PublishBodySHA256, "the publish's body hash is stored with the scan")
	require.Len(t, got.Results, 1)
	assert.Equal(t, []string{"agent"}, got.Results[0].ScannedRepositories, "acme/agent and agent are one repository")
	rows, _, err := repo.ListFindings(ctx, org, repositories.ShadowFindingFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].Scope)
	assert.Equal(t, "agent", *rows[0].Scope)

	// A repeat by the same token with the same body (the scan command
	// retries when the answer was lost) gets the saved outcome and writes
	// nothing; a different body is refused.
	code, resp = publishBodyTo(scan.ID, `{"complete":true,"scannedRepositories":["acme/agent"]}`, scanTokenClaims)
	assert.Equal(t, http.StatusConflict, code, resp)
	assert.Contains(t, resp, "already published")
	code, resp = publish(scanTokenClaims)
	require.Equal(t, http.StatusOK, code, resp)
	assert.Contains(t, resp, `"findingsCount":1`)
	again, err := repo.GetScan(ctx, org, scan.ID)
	require.NoError(t, err)
	assert.Equal(t, got.UpdatedAt, again.UpdatedAt, "the repeat does not touch the scan")

	got, err = repo.GetScan(ctx, org, otherScan.ID)
	require.NoError(t, err)
	assert.Equal(t, models.ShadowScanPending, got.Status, "the other scan is untouched")

	// A cancelled scan refuses its own token.
	code, resp = send("/api/v1/shadow-agents/scans/"+otherScan.ID.String()+"/cancel", "", adminClaims)
	require.Equal(t, http.StatusOK, code, resp)
	raw = otherScanToken
	code, resp = publishTo(otherScan.ID, scanTokenClaims)
	assert.Equal(t, http.StatusConflict, code, resp)
	assert.Contains(t, resp, models.ShadowScanCancelledMessage)

	// A scan whose results file was uploaded from the console stores no body
	// hash, so its scan token's publish of the same body is refused.
	const uploadedScanToken = "scan-token-3"
	uploaded := pendingScanWithToken(t, repo, org, conn.ID, uploadedScanToken)
	code, resp = send("/api/v1/shadow-agents/scans/"+uploaded.ID.String()+"/results", shadowScanPublishBody, adminClaims)
	require.Equal(t, http.StatusOK, code, resp)
	got, err = repo.GetScan(ctx, org, uploaded.ID)
	require.NoError(t, err)
	assert.Nil(t, got.PublishBodySHA256, "a console upload stores no body hash")
	raw = uploadedScanToken
	code, resp = publishTo(uploaded.ID, scanTokenClaims)
	assert.Equal(t, http.StatusConflict, code, resp)
	assert.Contains(t, resp, "already published")
}

// TestShadowScanUploadByAUserThroughTheRouteStack uploads a results file the
// way the console does, for a scan command without direct upload: no token is
// issued, and only a user who may create scans can upload.
func TestShadowScanUploadByAUserThroughTheRouteStack(t *testing.T) {
	withScanCommands(t)
	withScanClient(t)
	w := newCoreWorld(t)
	repo := shadowRepo(t)
	conn := githubConnection(t, repo, uuid.MustParse(w.org))

	out := mustCall(t, w.admin, http.StatusCreated, http.MethodPost,
		w.path("/shadow-agents/connections/%s/runner-scans", conn.ID), apiv1.ShadowRunnerScanRequest{})
	cmd := decodeAs[apiv1.ShadowRunnerScanResponse](t, out)
	t.Cleanup(func() { db.GetDB().Exec("DELETE FROM shadow_scans WHERE id = ?", cmd.ScanId) })
	assert.Nil(t, cmd.Token, "without direct upload no token is issued")

	path := w.path("/shadow-agents/scans/%s/results", cmd.ScanId)
	code, _ := call(t, w.reader, http.MethodPost, path, shadowScanPublishBody)
	assert.Equal(t, http.StatusForbidden, code, "a reader cannot upload")
	code, _ = call(t, w.stranger, http.MethodPost, path, shadowScanPublishBody)
	assert.Equal(t, http.StatusNotFound, code, "another organization's admin does not find the scan")
	out = mustCall(t, w.admin, http.StatusOK, http.MethodPost, path, shadowScanPublishBody)
	assert.Contains(t, string(out), `"findingsCount":1`)
}
