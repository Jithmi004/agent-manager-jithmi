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
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/wso2/agent-manager/agent-manager-service/config"
	"github.com/wso2/agent-manager/agent-manager-service/db"
	"github.com/wso2/agent-manager/agent-manager-service/models"
	"github.com/wso2/agent-manager/agent-manager-service/modkit"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/apiv1"
	"github.com/wso2/agent-manager/agent-manager-service/repositories"
	"github.com/wso2/agent-manager/agent-manager-service/services"
	"github.com/wso2/agent-manager/agent-manager-service/wiring"
)

// shadowScanPublishBody is a scan command's results: one agent in one
// repository.
const shadowScanPublishBody = `{"complete":true,"scannedRepositories":["acme/agent"],"failedRepositories":[],
	"agents":[{"externalId":"acme/agent:agent.py","name":"agent","repository":"agent",
	"attributes":{"reviewedBy":"rules"},
	"evidence":[{"code":"github.d2_agent_import","source":"agent.py","observed":{}}]}]}`

// withScanCommands sets the public address scan commands publish to, so the
// app built after it can create them.
func withScanCommands(t *testing.T) {
	t.Helper()
	cfg := config.GetConfig()
	orig := cfg.ServerPublicURL
	cfg.ServerPublicURL = "https://amp.example.com"
	t.Cleanup(func() { cfg.ServerPublicURL = orig })
}

// shadowScanTokens is a signer with the app's signing keys: its tokens are
// the ones the app issues and verifies.
func shadowScanTokens(t *testing.T) services.ShadowScanTokenSigner {
	t.Helper()
	tokens, err := services.NewAgentTokenManagerService(nil, config.GetConfig().JWTSigning, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	signer, ok := tokens.(services.ShadowScanTokenSigner)
	require.True(t, ok)
	return signer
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

// publishScan sends body to the scan publisher with the bearer token, as a
// scan command does: no sign-in token, only the scan token.
func publishScan(t *testing.T, app http.Handler, scanID, token, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/shadow-agent-publisher/scans/"+scanID+"/results", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// TestShadowScanPublishThroughTheRouteStack creates a scan command as an
// Admin, then publishes its results with the scan token it returned, through
// the real route stack: the scan token check, not the sign-in check. Its own
// token finishes the scan; no token, another kind of token signed with the
// same key, another scan's token and another organization's token do not.
func TestShadowScanPublishThroughTheRouteStack(t *testing.T) {
	withScanCommands(t)
	ctx := context.Background()
	w := newCoreWorld(t)
	org := uuid.MustParse(w.org)
	repo := shadowRepo(t)
	conn := githubConnection(t, repo, org)
	signer := shadowScanTokens(t)

	createCommand := func() apiv1.ShadowRunnerScanResponse {
		direct := true
		out := mustCall(t, w.admin, http.StatusCreated, http.MethodPost,
			w.path("/shadow-agents/connections/%s/runner-scans", conn.ID), apiv1.ShadowRunnerScanRequest{DirectUpload: &direct})
		got := decodeAs[apiv1.ShadowRunnerScanResponse](t, out)
		require.NotNil(t, got.Token)
		t.Cleanup(func() { db.GetDB().Exec("DELETE FROM shadow_scans WHERE id = ?", got.ScanId) })
		return got
	}
	cmd := createCommand()
	other := createCommand()
	assert.Equal(t, "https://amp.example.com", cmd.AmpUrl)
	assert.NotEmpty(t, cmd.Image)
	require.NotNil(t, cmd.ExpiresAt)
	assert.WithinDuration(t, time.Now().Add(time.Hour), *cmd.ExpiresAt, time.Minute, "a scan token lives one hour")
	scanID := uuid.MustParse(cmd.ScanId)
	pending, err := repo.GetScan(ctx, org, scanID)
	require.NoError(t, err)
	assert.Equal(t, models.ShadowScanPending, pending.Status)
	tokenSum := sha256.Sum256([]byte(*cmd.Token))
	assert.Equal(t, tokenSum[:], pending.ScanTokenSHA256, "the scan keeps the token's hash, never the token")

	// Refused before anything changes.
	strangerToken, _, err := signer.IssueScanToken(ctx, uuid.NewString())
	require.NoError(t, err)
	workload, _, err := signer.(services.WorkloadTokenSigner).IssueWorkload(
		modkit.Workload{Module: "m", Subject: "s", OrgID: w.org, Scopes: []string{services.ShadowScanTokenScope}}, time.Minute)
	require.NoError(t, err)
	for name, tc := range map[string]struct {
		token string
		want  int
	}{
		"no token":                        {"", http.StatusUnauthorized},
		"not a token":                     {"a-sign-in-token", http.StatusUnauthorized},
		"a workload token with the scope": {workload, http.StatusUnauthorized},
		"another organization's token":    {strangerToken, http.StatusNotFound},
		"another scan's token":            {*other.Token, http.StatusForbidden},
	} {
		code, resp := publishScan(t, w.admin, cmd.ScanId, tc.token, shadowScanPublishBody)
		assert.Equal(t, tc.want, code, "%s: %s", name, resp)
	}
	got, err := repo.GetScan(ctx, org, scanID)
	require.NoError(t, err)
	require.Equal(t, models.ShadowScanPending, got.Status, "a refused token changes nothing")

	// The scan's own token.
	code, resp := publishScan(t, w.admin, cmd.ScanId, *cmd.Token, shadowScanPublishBody)
	require.Equal(t, http.StatusOK, code, resp)
	assert.Contains(t, resp, `"status":"succeeded"`)
	assert.Contains(t, resp, `"findingsCount":1`)
	got, err = repo.GetScan(ctx, org, scanID)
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

	// A repeat with the same body (the answer was lost) gets the saved
	// outcome and writes nothing; a different body is refused.
	code, resp = publishScan(t, w.admin, cmd.ScanId, *cmd.Token, `{"complete":true,"scannedRepositories":["acme/agent"]}`)
	assert.Equal(t, http.StatusConflict, code, resp)
	assert.Contains(t, resp, "already published")
	code, resp = publishScan(t, w.admin, cmd.ScanId, *cmd.Token, shadowScanPublishBody)
	require.Equal(t, http.StatusOK, code, resp)
	assert.Contains(t, resp, `"findingsCount":1`)
	again, err := repo.GetScan(ctx, org, scanID)
	require.NoError(t, err)
	assert.Equal(t, got.UpdatedAt, again.UpdatedAt, "the repeat does not touch the scan")

	// A cancelled scan refuses its own token.
	mustCall(t, w.admin, http.StatusOK, http.MethodPost, w.path("/shadow-agents/scans/%s/cancel", other.ScanId), nil)
	code, resp = publishScan(t, w.admin, other.ScanId, *other.Token, shadowScanPublishBody)
	assert.Equal(t, http.StatusConflict, code, resp)
	assert.Contains(t, resp, models.ShadowScanCancelledMessage)

	// A scan whose results file was uploaded from the console stores no body
	// hash, so its scan token's publish of the same body is refused.
	uploaded := createCommand()
	mustCall(t, w.admin, http.StatusOK, http.MethodPost, w.path("/shadow-agents/scans/%s/results", uploaded.ScanId), shadowScanPublishBody)
	got, err = repo.GetScan(ctx, org, uuid.MustParse(uploaded.ScanId))
	require.NoError(t, err)
	assert.Nil(t, got.PublishBodySHA256, "a console upload stores no body hash")
	code, resp = publishScan(t, w.admin, uploaded.ScanId, *uploaded.Token, shadowScanPublishBody)
	assert.Equal(t, http.StatusConflict, code, resp)
	assert.Contains(t, resp, "already published")
}

// TestShadowScanUploadByAUserThroughTheRouteStack uploads a results file the
// way the console does, for a scan command without direct upload: no token is
// issued, and only a user who may create scans can upload.
func TestShadowScanUploadByAUserThroughTheRouteStack(t *testing.T) {
	withScanCommands(t)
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
