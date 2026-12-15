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
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/wso2/agent-manager/agent-manager-service/audit"
	"github.com/wso2/agent-manager/agent-manager-service/config"
	"github.com/wso2/agent-manager/agent-manager-service/models"
	"github.com/wso2/agent-manager/agent-manager-service/pkg/httpx"
	"github.com/wso2/agent-manager/agent-manager-service/repositories/repomocks"
	"github.com/wso2/agent-manager/agent-manager-service/utils"
)

const shadowScanTestToken = "eyJ.scan-token.SECRET"

// ssClientID and ssClientSecret are the scan client (SHADOW_RUNNER_CLIENT_ID
// and SHADOW_RUNNER_CLIENT_SECRET), a client of its own, unlike btClientID.
const (
	ssClientID     = "amp-shadow-scan-client"
	ssClientSecret = "scan-secret"
)

// stubScanTokenIssuer is a ShadowScanTokenIssuer with a func field.
type stubScanTokenIssuer struct {
	IssueScanTokenFunc func(ctx context.Context, ouID string) (string, time.Time, error)
}

func (s *stubScanTokenIssuer) IssueScanToken(ctx context.Context, ouID string) (string, time.Time, error) {
	return s.IssueScanTokenFunc(ctx, ouID)
}

func shadowRunner(issuer ShadowScanTokenIssuer) ShadowScanRunner {
	return ShadowScanRunner{
		Issuer: issuer, ClientID: ssClientID, AMPURL: "https://amp.example.com",
		Image: "ghcr.io/wso2/amp-agent-discovery-scanner:v1.1.0",
	}
}

func newRunnerShadowSvc(repo *repomocks.ShadowAgentRepositoryMock, runner ShadowScanRunner) ShadowAgentService {
	return NewShadowAgentServiceWithScanRunner(repo, ShadowConnectors{}, fakeAgentLookup{}, discardLogger(), runner)
}

// shadowRepoWith returns a repository holding one connection of provider.
func shadowRepoWith(conn models.ShadowConnection) *repomocks.ShadowAgentRepositoryMock {
	return &repomocks.ShadowAgentRepositoryMock{
		GetConnectionFunc: func(_ context.Context, orgID uuid.UUID, id uuid.UUID) (*models.ShadowConnection, error) {
			if orgID != shadowTestOrg || id != conn.ID {
				return nil, gorm.ErrRecordNotFound
			}
			c := conn
			return &c, nil
		},
	}
}

func TestShadowCreateRunnerScan_CreatesPendingScanAndReturnsParts(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Name: "GitHub", Provider: models.ShadowProviderGitHub}
	repo := shadowRepoWith(conn)
	var created *models.ShadowScan
	repo.CreatePendingScanFunc = func(_ context.Context, s *models.ShadowScan) error {
		created = s
		return nil
	}
	exp := time.Date(2026, 11, 17, 11, 0, 0, 0, time.UTC)
	issuer := &stubScanTokenIssuer{IssueScanTokenFunc: func(_ context.Context, ouID string) (string, time.Time, error) {
		assert.Nil(t, created, "the token is obtained before the scan is created")
		assert.Equal(t, shadowTestOU, ouID)
		return shadowScanTestToken, exp, nil
	}}
	rec := &recordingAuditor{}
	ctx := audit.WithRecorder(context.Background(), rec)

	got, err := newRunnerShadowSvc(repo, shadowRunner(issuer)).CreateRunnerScan(ctx, shadowTestOU, conn.ID,
		models.ShadowScanOptions{AIReview: true, DirectUpload: true})
	require.NoError(t, err)

	require.NotNil(t, created)
	assert.Equal(t, models.ShadowScanPending, created.Status)
	assert.Equal(t, shadowTestOrg, created.OrgID)
	assert.Equal(t, []string{conn.ID.String()}, created.ConnectionIDs)
	assert.Equal(t, models.ShadowScanOptions{AIReview: true, DirectUpload: true}, created.Options)
	wantHash := sha256.Sum256([]byte(shadowScanTestToken))
	assert.Equal(t, wantHash[:], created.ScanTokenSHA256, "the scan keeps the token's hash")
	assert.NotContains(t, string(created.ScanTokenSHA256), shadowScanTestToken, "and never the token")
	assert.NotContains(t, fmt.Sprintf("%+v", *created), shadowScanTestToken)
	assert.Equal(t, created.ID, got.ScanID)
	assert.Equal(t, shadowScanTestToken, got.Token)
	assert.Equal(t, exp, got.ExpiresAt)
	assert.Equal(t, "https://amp.example.com", got.AMPURL)
	assert.Equal(t, "ghcr.io/wso2/amp-agent-discovery-scanner:v1.1.0", got.Image)

	require.Len(t, rec.events, 2, "intent and outcome")
	assert.Equal(t, audit.ActionShadowScanTokenIssue, rec.events[0].Action)
	assert.Equal(t, audit.OutcomeUnknown, rec.events[0].Outcome)
	assert.Equal(t, audit.OutcomeSuccess, rec.events[1].Outcome)
	for _, e := range rec.events {
		assert.NotContains(t, fmt.Sprint(e), shadowScanTestToken, "the token never reaches the audit trail")
	}
}

func TestShadowCreateRunnerScan_RefusesWithoutAuditTrail(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	// CreatePendingScanFunc and the issuer are nil: reaching either panics.
	svc := newRunnerShadowSvc(shadowRepoWith(conn), shadowRunner(&stubScanTokenIssuer{}))
	_, err := svc.CreateRunnerScan(context.Background(), shadowTestOU, conn.ID, models.ShadowScanOptions{DirectUpload: true})
	require.ErrorIs(t, err, audit.ErrRecorderUnavailable)
}

// Without direct upload no token is issued (the issuer's func is nil, so a
// call panics) and the scan is audited as created, not as a token issue, but
// the pending scan is created and the command's parts are returned.
func TestShadowCreateRunnerScan_WithoutDirectUploadIssuesNoToken(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Name: "GitHub", Provider: models.ShadowProviderGitHub}
	repo := shadowRepoWith(conn)
	var created *models.ShadowScan
	repo.CreatePendingScanFunc = func(_ context.Context, s *models.ShadowScan) error {
		created = s
		return nil
	}
	rec := &recordingAuditor{}
	ctx := audit.WithRecorder(context.Background(), rec)

	got, err := newRunnerShadowSvc(repo, shadowRunner(&stubScanTokenIssuer{})).CreateRunnerScan(ctx, shadowTestOU, conn.ID,
		models.ShadowScanOptions{AIReview: true})
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.Equal(t, models.ShadowScanPending, created.Status)
	assert.Equal(t, models.ShadowScanOptions{AIReview: true}, created.Options, "directUpload is stored as false")
	assert.Nil(t, created.ScanTokenSHA256, "no token, so no token hash")
	assert.Equal(t, created.ID, got.ScanID)
	assert.Empty(t, got.Token)
	assert.True(t, got.ExpiresAt.IsZero())
	assert.Equal(t, "https://amp.example.com", got.AMPURL)
	assert.Equal(t, "ghcr.io/wso2/amp-agent-discovery-scanner:v1.1.0", got.Image)
	require.Len(t, rec.events, 1, "one semantic record replaces the route's token-issue envelope")
	assert.Equal(t, audit.ActionShadowScanCreate, rec.events[0].Action)
	assert.Equal(t, shadowTestOU, rec.events[0].OUID)
	for _, e := range rec.events {
		assert.NotEqual(t, audit.ActionShadowScanTokenIssue, e.Action, "no token, so no token audit")
	}
}

func TestShadowCreateRunnerScan_MintFailureLeavesNoScan(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	// CreatePendingScanFunc is nil: creating a scan after a failed mint panics.
	repo := shadowRepoWith(conn)
	signingDown := errors.New("active signing key not found")
	issuer := &stubScanTokenIssuer{IssueScanTokenFunc: func(context.Context, string) (string, time.Time, error) {
		return "", time.Time{}, signingDown
	}}
	rec := &recordingAuditor{}
	ctx := audit.WithRecorder(context.Background(), rec)

	got, err := newRunnerShadowSvc(repo, shadowRunner(issuer)).CreateRunnerScan(ctx, shadowTestOU, conn.ID,
		models.ShadowScanOptions{DirectUpload: true})
	require.Error(t, err)
	assert.Nil(t, got)
	assert.ErrorIs(t, err, signingDown)
	assert.Empty(t, repo.CreatePendingScanCalls(), "a failed mint leaves no pending scan")
	require.Len(t, rec.events, 2)
	assert.Equal(t, audit.OutcomeFailure, rec.events[1].Outcome)
}

func TestShadowCreateRunnerScan_CreateScanFailureDropsTheToken(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	repo := shadowRepoWith(conn)
	repo.CreatePendingScanFunc = func(context.Context, *models.ShadowScan) error { return errors.New("db down") }
	issuer := &stubScanTokenIssuer{IssueScanTokenFunc: func(context.Context, string) (string, time.Time, error) {
		return shadowScanTestToken, time.Now().Add(time.Hour), nil
	}}
	rec := &recordingAuditor{}
	ctx := audit.WithRecorder(context.Background(), rec)

	got, err := newRunnerShadowSvc(repo, shadowRunner(issuer)).CreateRunnerScan(ctx, shadowTestOU, conn.ID,
		models.ShadowScanOptions{DirectUpload: true})
	require.Error(t, err)
	assert.Nil(t, got, "no token without a scan")
	assert.NotContains(t, err.Error(), shadowScanTestToken)
	require.Len(t, rec.events, 2)
	assert.Equal(t, audit.OutcomeFailure, rec.events[1].Outcome)
	for _, e := range rec.events {
		assert.NotContains(t, fmt.Sprint(e), shadowScanTestToken)
	}
}

// A platform deleted after it was read but before its scan was created is
// not found: no pending scan is left waiting for a platform that is gone.
func TestShadowCreateRunnerScan_PlatformDeletedMeanwhile(t *testing.T) {
	conn := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	repo := shadowRepoWith(conn)
	repo.CreatePendingScanFunc = func(context.Context, *models.ShadowScan) error { return gorm.ErrRecordNotFound }
	_, err := newRunnerShadowSvc(repo, shadowRunner(&stubScanTokenIssuer{})).
		CreateRunnerScan(auditableCtx(t), shadowTestOU, conn.ID, models.ShadowScanOptions{})
	require.ErrorIs(t, err, utils.ErrShadowConnectionNotFound)
}

func TestShadowCreateRunnerScan_RejectsInvalidRequests(t *testing.T) {
	cloud := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderOpenAI}
	source := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}

	t.Run("cloud platform", func(t *testing.T) {
		svc := newRunnerShadowSvc(shadowRepoWith(cloud), shadowRunner(&stubScanTokenIssuer{}))
		_, err := svc.CreateRunnerScan(auditableCtx(t), shadowTestOU, cloud.ID, models.ShadowScanOptions{})
		assert.ErrorIs(t, err, httpx.ErrInvalidInput)
	})
	t.Run("connection not found", func(t *testing.T) {
		svc := newRunnerShadowSvc(shadowRepoWith(source), shadowRunner(&stubScanTokenIssuer{}))
		_, err := svc.CreateRunnerScan(auditableCtx(t), shadowTestOU, uuid.New(), models.ShadowScanOptions{})
		assert.ErrorIs(t, err, utils.ErrShadowConnectionNotFound)
	})
	t.Run("repository failure is not not-found", func(t *testing.T) {
		repo := &repomocks.ShadowAgentRepositoryMock{
			GetConnectionFunc: func(context.Context, uuid.UUID, uuid.UUID) (*models.ShadowConnection, error) {
				return nil, errors.New("db down")
			},
		}
		_, err := newRunnerShadowSvc(repo, shadowRunner(&stubScanTokenIssuer{})).
			CreateRunnerScan(auditableCtx(t), shadowTestOU, source.ID, models.ShadowScanOptions{})
		require.Error(t, err)
		assert.NotErrorIs(t, err, utils.ErrShadowConnectionNotFound)
	})
}

func TestShadowCreateRunnerScan_NotSetUp(t *testing.T) {
	source := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	with := func(edit func(*config.Config)) config.Config {
		cfg := shadowRunnerConfig()
		edit(&cfg)
		return cfg
	}
	tests := []struct {
		name    string
		cfg     config.Config
		want    []string
		notWant []string
	}{
		{
			name:    "no SERVER_PUBLIC_URL",
			cfg:     with(func(c *config.Config) { c.ServerPublicURL = "" }),
			want:    []string{"they need SERVER_PUBLIC_URL to be set"},
			notWant: []string{"SHADOW_RUNNER_IMAGE", "SHADOW_RUNNER_CLIENT"},
		},
		{
			name:    "no image",
			cfg:     with(func(c *config.Config) { c.ShadowRunner.Image = "" }),
			want:    []string{"they need SHADOW_RUNNER_IMAGE to be set"},
			notWant: []string{"SERVER_PUBLIC_URL", "SHADOW_RUNNER_CLIENT"},
		},
		{
			name: "both",
			cfg:  config.Config{},
			want: []string{"they need SERVER_PUBLIC_URL and SHADOW_RUNNER_IMAGE to be set"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// CreatePendingScanFunc is nil: reaching it panics.
			runner := NewShadowScanRunner(tc.cfg, discardLogger())
			assert.Nil(t, runner.Issuer, "no scan token can be issued")
			for _, direct := range []bool{false, true} {
				_, err := newRunnerShadowSvc(shadowRepoWith(source), runner).
					CreateRunnerScan(auditableCtx(t), shadowTestOU, source.ID, models.ShadowScanOptions{DirectUpload: direct})
				require.ErrorIs(t, err, utils.ErrShadowScanCommandUnavailable)
				for _, w := range tc.want {
					assert.Contains(t, err.Error(), w)
				}
				for _, w := range tc.notWant {
					assert.NotContains(t, err.Error(), w)
				}
			}
		})
	}

	// NewShadowAgentService refuses scan commands as not set up, without
	// naming a setting it cannot know is missing.
	_, err := NewShadowAgentService(shadowRepoWith(source), ShadowConnectors{}, fakeAgentLookup{}, discardLogger()).
		CreateRunnerScan(auditableCtx(t), shadowTestOU, source.ID, models.ShadowScanOptions{})
	require.ErrorIs(t, err, utils.ErrShadowScanCommandUnavailable)
	assert.Equal(t, utils.ErrShadowScanCommandUnavailable.Error(), err.Error())
}

// shadowRunnerConfig is a server whose users sign in through the ThunderID at
// THUNDER_BASE_URL, with the scan client set up: direct upload is available.
func shadowRunnerConfig() config.Config {
	return config.Config{
		ServerPublicURL:  "https://amp.example.com",
		AuthMode:         config.AuthModeIDP,
		IdentityProvider: config.IdentityProviderConfig{Bundled: true},
		Thunder:          config.ThunderConfig{BaseURL: "https://thunder.example.com"},
		IDP:              config.IDPConfig{ClientID: btClientID, ClientSecret: btClientSecret},
		ShadowRunner: config.ShadowRunnerConfig{
			ClientID: ssClientID, ClientSecret: ssClientSecret, Image: "ghcr.io/wso2/amp-agent-discovery-scanner:v1.1.0",
		},
		KeyManagerConfigurations: config.KeyManagerConfigurations{Audience: []string{btClientID, ssClientID}},
	}
}

// Direct upload needs a scan token from the sign-in ThunderID (THUNDER_BASE_URL). Without one, a
// scan command with direct upload is refused with the reason, and one without
// it still works: its results file is uploaded from the console.
func TestShadowCreateRunnerScan_DirectUploadUnavailable(t *testing.T) {
	source := models.ShadowConnection{ID: uuid.New(), OrgID: shadowTestOrg, Provider: models.ShadowProviderGitHub}
	with := func(edit func(*config.Config)) config.Config {
		cfg := shadowRunnerConfig()
		edit(&cfg)
		return cfg
	}
	tests := []struct {
		name string
		cfg  config.Config
		want string
	}{
		{name: "file sign-in", cfg: with(func(c *config.Config) { c.AuthMode = config.AuthModeFile }), want: "AUTH_MODE idp"},
		{
			name: "another identity provider",
			cfg:  with(func(c *config.Config) { c.IdentityProvider.Bundled = false }),
			want: "not another IDP_ISSUER",
		},
		{name: "no ThunderID address", cfg: with(func(c *config.Config) { c.Thunder.BaseURL = "" }), want: "THUNDER_BASE_URL"},
		{
			name: "no scan client",
			cfg:  with(func(c *config.Config) { c.ShadowRunner.ClientID = "" }),
			want: "it needs SHADOW_RUNNER_CLIENT_ID to be set",
		},
		{
			name: "no scan client secret",
			cfg:  with(func(c *config.Config) { c.ShadowRunner.ClientSecret = "" }),
			want: "it needs SHADOW_RUNNER_CLIENT_SECRET to be set",
		},
		{
			name: "the scan client is the service's own client",
			cfg:  with(func(c *config.Config) { c.ShadowRunner.ClientID = btClientID }),
			want: "SHADOW_RUNNER_CLIENT_ID must be a client of its own, not IDP_CLIENT_ID",
		},
		{
			name: "the audience does not admit the scan client",
			cfg:  with(func(c *config.Config) { c.KeyManagerConfigurations.Audience = []string{btClientID} }),
			want: "KEY_MANAGER_AUDIENCE must admit SHADOW_RUNNER_CLIENT_ID",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := NewShadowScanRunner(tc.cfg, discardLogger())
			assert.Nil(t, runner.Issuer, "no scan token can be issued")

			// CreatePendingScanFunc is nil: reaching it panics.
			_, err := newRunnerShadowSvc(shadowRepoWith(source), runner).
				CreateRunnerScan(auditableCtx(t), shadowTestOU, source.ID, models.ShadowScanOptions{DirectUpload: true})
			require.ErrorIs(t, err, utils.ErrShadowScanCommandUnavailable)
			assert.Contains(t, err.Error(), "direct upload is not available")
			assert.Contains(t, err.Error(), tc.want)
			assert.Contains(t, err.Error(), "upload the results file instead")

			repo := shadowRepoWith(source)
			repo.CreatePendingScanFunc = func(context.Context, *models.ShadowScan) error { return nil }
			out, err := newRunnerShadowSvc(repo, runner).
				CreateRunnerScan(auditableCtx(t), shadowTestOU, source.ID, models.ShadowScanOptions{})
			require.NoError(t, err, "a scan command without direct upload still works")
			assert.Empty(t, out.Token)
		})
	}
}

func TestNewShadowScanRunner(t *testing.T) {
	cfg := shadowRunnerConfig()
	cfg.ServerPublicURL = "https://amp.example.com/"
	cfg.ShadowRunner.Image = "img"
	cfg.ShadowRunner.ClientID = ""

	runner := NewShadowScanRunner(cfg, discardLogger())
	assert.Nil(t, runner.Issuer, "the service's own client is set, but no scan client: no issuer")
	assert.Equal(t, "https://amp.example.com", runner.AMPURL)
	assert.Equal(t, "img", runner.Image)
	assert.Empty(t, runner.unavailable, "scan commands without direct upload still work")

	cfg.ShadowRunner.ClientID = " " + ssClientID + " "
	cfg.ShadowRunner.OrgTokenEndpointEnabled = true
	runner = NewShadowScanRunner(cfg, discardLogger())
	require.NotNil(t, runner.Issuer)
	minter := runner.Issuer.(*shadowScanTokenIssuer).minter
	assert.True(t, minter.orgTokenEndpoint)
	assert.Equal(t, "https://thunder.example.com/oauth2/token", minter.idpTokenURL, "the sign-in ThunderID's token endpoint")
	assert.Equal(t, ssClientID, minter.clientID, "minted with the scan client")
	assert.Equal(t, ssClientSecret, minter.clientSecret, "minted with the scan client's secret")
	assert.Equal(t, ssClientID, runner.ClientID, "the audit trail names the scan client")
	assert.Empty(t, runner.unavailable)

	// SHADOW_RUNNER_AMP_URL, when set, is the address the command publishes to.
	cfg.ShadowRunner.AMPURL = " http://host.docker.internal:9000/ "
	runner = NewShadowScanRunner(cfg, discardLogger())
	assert.Equal(t, "http://host.docker.internal:9000", runner.AMPURL)

	// Without an image (a source build with SHADOW_RUNNER_IMAGE unset), the
	// service still starts, and scan commands are off and say why.
	cfg.ShadowRunner.Image = ""
	runner = NewShadowScanRunner(cfg, discardLogger())
	assert.Nil(t, runner.Issuer, "no issuer without an image")
	assert.Contains(t, runner.unavailable, "they need SHADOW_RUNNER_IMAGE to be set")
}

// When ThunderID's public address is not reachable from here
// (THUNDER_RESOLVE_TO_HOST), the token is requested from that host over plain
// HTTP, keeping the public host name.
func TestShadowScanTokenEndpoint(t *testing.T) {
	cfg := shadowRunnerConfig()
	tokenURL, _ := shadowScanTokenEndpoint(cfg)
	assert.Equal(t, "https://thunder.example.com/oauth2/token", tokenURL)

	cfg.Thunder.ResolveToHost = "thunder:8090"
	tokenURL, client := shadowScanTokenEndpoint(cfg)
	assert.Equal(t, "http://thunder.example.com/oauth2/token", tokenURL)
	require.NotNil(t, client.Transport, "every request is dialled to THUNDER_RESOLVE_TO_HOST")
}

// shadowScanIssuer is the real issuer against a fake identity provider.
func shadowScanIssuer(t *testing.T, idp *btIdP) ShadowScanTokenIssuer {
	t.Helper()
	srv := idp.server(t)
	return &shadowScanTokenIssuer{
		minter: newOrgClientTokenMinter(srv.URL+"/oauth2/token", ssClientID, ssClientSecret, "", true, srv.Client()),
	}
}

func shadowScanToken(t *testing.T, expiresIn time.Duration) string {
	t.Helper()
	claims := btClaims(btOrg, ssClientID, expiresIn)
	claims["scope"] = ocShadowPublishScope
	return btToken(t, claims)
}

func TestShadowScanTokenIssuer_IssuesAPublishTokenForTheOrganization(t *testing.T) {
	token := shadowScanToken(t, 55*time.Minute)
	idp := &btIdP{status: http.StatusOK, body: `{"access_token":"` + token + `"}`}
	issuer := shadowScanIssuer(t, idp)

	got, expiresAt, err := issuer.IssueScanToken(context.Background(), btOrg)
	require.NoError(t, err)
	assert.Equal(t, token, got)
	assert.WithinDuration(t, time.Now().Add(55*time.Minute), expiresAt, time.Minute)
	assert.Equal(t, "/ou/"+btOrg+"/oauth2/token", idp.path, "the organization's token endpoint")
	assert.Equal(t, []string{ocShadowPublishScope}, idp.form["scope"], "the publish scope only")
	assert.NotContains(t, idp.form, "resource", "no resource is requested")
}

// The scan issuer accepts only a token issued to the scan client: a token the
// identity provider issued to the service's own client is dropped unseen.
func TestShadowScanTokenIssuer_RefusesATokenOfAnotherClient(t *testing.T) {
	claims := btClaims(btOrg, btClientID, time.Hour)
	claims["scope"] = ocShadowPublishScope
	token := btToken(t, claims)
	idp := &btIdP{status: http.StatusOK, body: `{"access_token":"` + token + `"}`}

	got, _, err := shadowScanIssuer(t, idp).IssueScanToken(context.Background(), btOrg)
	require.Error(t, err)
	assert.Empty(t, got)
	assert.Contains(t, err.Error(), "not \""+ssClientID+"\"")
	assert.NotContains(t, err.Error(), token)
}

func TestShadowScanTokenIssuer_RefusesAShortLivedToken(t *testing.T) {
	token := shadowScanToken(t, 40*time.Minute)
	idp := &btIdP{status: http.StatusOK, body: `{"access_token":"` + token + `"}`}

	got, _, err := shadowScanIssuer(t, idp).IssueScanToken(context.Background(), btOrg)
	require.Error(t, err)
	assert.Empty(t, got)
	assert.Contains(t, err.Error(), "less than")
	assert.NotContains(t, err.Error(), token)
}
